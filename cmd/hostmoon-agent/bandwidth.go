package main

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"hostmoon/internal/agent/lifecycle"
	"hostmoon/pkg/model"
)

func (rt *agentRuntime) reconcileBandwidthLocked(effModules model.ModulesConfig, oldInboundAddr string) {
	if rt.bwEng != nil {
		newInbound := ""
		if rt.inbound != nil {
			newInbound = rt.inbound.ActualListenAddr()
		}
		if !(effModules.NetProbe || effModules.Ops) {
			rt.bwEng.CancelAll()
		} else if newInbound == "" || newInbound != oldInboundAddr || (rt.policy != nil && !rt.policy.AllowInbound) {
			// 入站关闭、换端口/换网卡或策略收紧时，立即关闭关联活跃 UDP 阶段（Astra P0-1）
			rt.bwEng.CancelAllUDP()
		}
	}
}

// tryAcquireBWSlot 将带宽测速的排空准入判断与活跃计数合并在 rt.mu 同一把锁内，彻底消除排空 TOCTOU 竞态（Astra P1-2）。
func (rt *agentRuntime) tryAcquireBWSlot() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.draining {
		return false
	}
	rt.inFlightBW++
	return true
}

func (rt *agentRuntime) releaseBWSlot() {
	rt.mu.Lock()
	if rt.inFlightBW > 0 {
		rt.inFlightBW--
	}
	rt.mu.Unlock()
}

func (rt *agentRuntime) activeBandwidth() int {
	rt.mu.RLock()
	active := rt.inFlightBW
	rt.mu.RUnlock()
	if rt.bwEng != nil {
		active = max(active, rt.bwEng.ActiveCount())
	}
	return active
}

func (rt *agentRuntime) udpBindEndpoint(family string) (string, string, error) {
	rt.reloadPolicyIfChanged()
	actual, v6Only := rt.inbound.ActualListenEndpoint()
	rt.mu.RLock()
	pol := rt.policy
	rt.mu.RUnlock()
	return resolveUDPBindEndpoint(actual, family, v6Only, pol)
}

// resolveUDPBindEndpoint 严格基于运行中的入站实际监听端点、底层 IPV6_V6ONLY 状态与 policy.json 解析允许绑定的 UDP 地址，
// 绝不扩大监听网卡范围，且实际监听为空或地址族不符时立即拒绝（Astra P0-1）。
func resolveUDPBindEndpoint(actualInboundAddr, family string, v6Only bool, pol *lifecycle.LocalPolicy) (network, bindAddr string, err error) {
	actualInboundAddr = strings.TrimSpace(actualInboundAddr)
	if actualInboundAddr == "" {
		return "", "", errors.New("当前节点未运行入站监听，无法启用 UDP 测速")
	}
	if pol != nil && !pol.AllowInbound {
		return "", "", errors.New("本机策略已禁止入站监听，无法启用 UDP 测速")
	}
	host, portStr, splitErr := net.SplitHostPort(actualInboundAddr)
	if splitErr != nil || portStr == "" {
		return "", "", fmt.Errorf("入站监听地址无效: %q", actualInboundAddr)
	}
	port, perr := strconv.Atoi(portStr)
	if perr != nil || port <= 0 || port > 65535 {
		return "", "", fmt.Errorf("入站监听端口无效: %q", portStr)
	}

	wantV6 := strings.EqualFold(strings.TrimSpace(family), "ipv6")
	network = "udp4"
	if wantV6 {
		network = "udp6"
	}

	var bindHost string
	if host == "" {
		if wantV6 {
			bindHost = "::"
		} else {
			bindHost = "0.0.0.0"
		}
	} else {
		ip := net.ParseIP(host)
		if ip == nil {
			return "", "", fmt.Errorf("无法识别入站监听 IP: %q", host)
		}
		if ip.IsUnspecified() {
			// 若入站仅绑定 0.0.0.0（纯 IPv4）则拒绝 IPv6 UDP
			if ip.To4() != nil && wantV6 {
				return "", "", errors.New("入站仅监听 IPv4，不支持 IPv6 UDP 测速")
			}
			// 若入站为 [::] 且底层套接字开启了 IPV6_V6ONLY，则禁止自动放开 udp4（Astra P0-1）
			if ip.To4() == nil && !wantV6 && v6Only {
				return "", "", errors.New("入站为纯 IPv6（IPV6_V6ONLY），不支持 IPv4 UDP 测速")
			}
			if wantV6 {
				bindHost = "::"
			} else {
				bindHost = "0.0.0.0"
			}
		} else {
			// 具体接口 IP（如 127.0.0.1 / 内网网卡 / 指定公网 IP）：严格保持原接口与原地址族，绝不放宽
			isV4 := ip.To4() != nil
			if wantV6 && isV4 {
				return "", "", errors.New("入站监听地址为 IPv4，不支持 IPv6 UDP 测速")
			}
			if !wantV6 && !isV4 {
				return "", "", errors.New("入站监听地址为 IPv6，不支持 IPv4 UDP 测速")
			}
			bindHost = ip.String()
		}
	}

	bindAddr = net.JoinHostPort(bindHost, portStr)
	if pol != nil && !lifecycle.IsListenAddrAllowed(pol, bindAddr) {
		return "", "", fmt.Errorf("UDP 绑定地址 %s 超出本机策略允许范围", bindAddr)
	}
	return network, bindAddr, nil
}
