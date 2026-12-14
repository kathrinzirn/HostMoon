package storage

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"hostmoon/pkg/model"
)

// 旧版使用两个小写字母的渠道命名空间。只在读取已保存的数据时识别旧格式。
func legacyChannelKey(key, field string) bool {
	prefix, name, ok := strings.Cut(key, "_")
	return ok && name == field && len(prefix) == 2 &&
		prefix[0] >= 'a' && prefix[0] <= 'z' && prefix[1] >= 'a' && prefix[1] <= 'z'
}

// 只在读取已持久化的渠道时兼容旧版带命名空间的 Webhook 名称。
// 写入端仍严格校验本构建支持的类型，地址、凭据作用域沿用 mergeChannelConfig 的校验。
func storedChannelKind(kind string) string {
	if kind == "webhook" || legacyChannelKey(kind, "webhook") {
		return model.WebhookChannelKind()
	}
	return kind
}

var channelSecretKeys = [...]string{"bot_token", "hmac_secret", "proxy_url", "webhook_secret"}
var channelScopeKeys = [...]string{
	"url", "api_base_url", "chat_id", "allow_insecure_http", "allow_private_net", "admin_user_ids",
}

func activeChannelKey(key string) bool {
	return key == "secret_token" || key == "mention" || key == model.TelegramMentionKey() ||
		slices.Contains(channelScopeKeys[:], key) || slices.Contains(channelSecretKeys[:], key)
}

// 同一 Telegram 提及字段曾带有模块前缀。只从已有记录读取旧命名空间，
// 显式提交的当前字段（包括空字符串）始终优先，避免换版后恢复旧提及对象。
func normalizeStoredMention(config map[string]any) {
	preferred := model.TelegramMentionKey()
	var alternate string
	for key := range config {
		if key == preferred {
			continue
		}
		if key != "mention" && !legacyChannelKey(key, "mention") {
			continue
		}
		if alternate != "" {
			// 多个旧名无法确定来源时，不推断提及对象。
			return
		}
		alternate = key
	}
	if alternate == "" {
		return
	}
	if _, exists := config[preferred]; !exists {
		config[preferred] = config[alternate]
	}
	delete(config, alternate)
}

func channelConfigForBuild(config map[string]any) map[string]any {
	if config == nil {
		return nil
	}
	cfg := make(map[string]any, len(config))
	for key, value := range config {
		if activeChannelKey(key) {
			cfg[key] = value
		}
	}
	normalizeStoredMention(cfg)
	return cfg
}

func channelSecret(config map[string]any, key string) string {
	value, _ := config[key].(string)
	return strings.TrimSpace(value)
}

// 仅在同一投递范围内允许旧客户端以空值、缺省或占位符保留已配置的凭据。
// 比较在读取旧渠道的写事务中完成，特别是自定义 Telegram 端点及代理也会接触凭据。
func mergeChannelConfig(ch *model.AlertChannel, oldKind string, old map[string]any) (map[string]any, error) {
	cfg := channelConfigForBuild(ch.Config)
	if cfg == nil {
		cfg = make(map[string]any)
	}
	// 两种历史键指向同一份回调凭据。显式改动优先于占位，避免别名遮蔽新值。
	if err := mergeWebhookSecretAliases(cfg); err != nil {
		return nil, err
	}
	sameScope := oldKind == ch.Kind
	for _, key := range []string{"url", "api_base_url"} {
		if cfg[key] == SecretPlaceholder {
			if !sameScope || channelSecret(old, key) == "" {
				return nil, errors.New("渠道没有可沿用的地址")
			}
			cfg[key] = old[key]
		}
	}
	for _, key := range channelScopeKeys {
		next, supplied := cfg[key]
		prev, exists := old[key]
		if !supplied && exists && oldKind == ch.Kind {
			// 旧版页面不编辑 api_base_url 等字段；缺省不得悄悄切回另一条路由。
			cfg[key] = prev
			continue
		}
		if !reflect.DeepEqual(prev, next) && !(prev == nil && (next == "" || next == false)) {
			sameScope = false
		}
	}
	if proxy := channelSecret(cfg, "proxy_url"); proxy != "" && proxy != SecretPlaceholder && proxy != channelSecret(old, "proxy_url") {
		sameScope = false
	}

	// 未装配的模块不能通过通用接口改写配置，在同一投递范围内原样保留旧值。
	if sameScope {
		for key, value := range old {
			_, submitted := cfg[key]
			if !activeChannelKey(key) || key == model.TelegramMentionKey() && !submitted {
				cfg[key] = value
			}
		}
	}

	for _, key := range channelSecretKeys {
		if value := cfg[key]; value != nil {
			if _, ok := value.(string); !ok {
				return nil, fmt.Errorf("渠道凭据 %s 需为字符串", key)
			}
		}
		next := channelSecret(cfg, key)
		if next != "" && next != SecretPlaceholder {
			continue
		}
		previous := channelSecret(old, key)
		if key == "webhook_secret" && previous == "" {
			previous = channelSecret(old, "secret_token")
		}
		if previous == "" || previous == SecretPlaceholder || oldKind != ch.Kind {
			if next == SecretPlaceholder {
				return nil, fmt.Errorf("当前渠道没有可沿用的 %s，请重新填写", key)
			}
			delete(cfg, key)
			continue
		}
		if !sameScope {
			return nil, fmt.Errorf("渠道地址或凭据使用范围已变化，请重新填写 %s", key)
		}
		cfg[key] = previous
	}
	return cfg, nil
}

func mergeWebhookSecretAliases(cfg map[string]any) error {
	var chosen string
	for _, key := range []string{"webhook_secret", "secret_token"} {
		if cfg[key] == nil {
			continue
		}
		if _, ok := cfg[key].(string); !ok {
			return errors.New("回调凭据需为字符串")
		}
		v := channelSecret(cfg, key)
		if v == "" {
			continue
		}
		if v == SecretPlaceholder && chosen != "" {
			continue
		}
		if chosen != "" && chosen != SecretPlaceholder && chosen != v {
			return errors.New("重复提交的回调凭据不一致")
		}
		chosen = v
	}
	delete(cfg, "secret_token")
	if chosen != "" {
		cfg["webhook_secret"] = chosen
	}
	return nil
}

// MaskedAlertChannel 为 HTTP 和 MCP 保存、列表结果生成独立副本，不修改投递所用配置。
func MaskedAlertChannel(ch model.AlertChannel) model.AlertChannel {
	if ch.Config != nil {
		ch.Config = maskChannelValues(ch.Config).(map[string]any)
	}
	return ch
}

func maskChannelValues(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, field := range v {
			key := strings.ToLower(strings.TrimSpace(k))
			if strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") ||
				strings.Contains(key, "key") || key == "url" || key == "api_base_url" || key == "proxy_url" || key == "authorization" || key == "credential" {
				if s, ok := field.(string); field == nil || (ok && strings.TrimSpace(s) == "") {
					out[k] = ""
				} else {
					out[k] = SecretPlaceholder
				}
				continue
			}
			out[k] = maskChannelValues(field)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i := range v {
			out[i] = maskChannelValues(v[i])
		}
		return out
	default:
		return v
	}
}
