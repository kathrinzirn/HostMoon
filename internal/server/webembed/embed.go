package webembed

import (
	"embed"
	"errors"
	"io/fs"
	"regexp"
	"strings"
)

//go:embed all:dist unbuilt/index.html
var rawDist embed.FS

// Validate 在控制面启动前核对入口与其直接引用。空目录不能被打包成可上线的服务。
func Validate() error {
	index, err := rawDist.ReadFile("dist/index.html")
	if err != nil {
		return errors.New("缺少内嵌 Web 页面，请从项目根目录运行 make server 后重新启动")
	}
	refs := regexp.MustCompile(`(?:src|href)="/(assets/[^"?#]+)`).FindAllSubmatch(index, -1)
	entry := false
	for _, ref := range refs {
		path := string(ref[1])
		if file, err := fs.Stat(rawDist, "dist/"+path); err != nil || !file.Mode().IsRegular() || file.Size() == 0 {
			return errors.New("缺少有效的 Web 依赖文件，请重新运行 make server")
		}
		if strings.HasSuffix(path, ".js") {
			entry = true
		}
	}
	if !entry {
		return errors.New("未找到 Web 页面脚本入口，请重新运行 make server")
	}
	return nil
}

// DistFS 在单独装配 HTTP 组件而尚未生成前端时，提供可读的构建提示页。
// 正式服务启动还须通过 Validate，不能使用提示页替代完整构建。
func DistFS() (fs.FS, error) {
	if _, err := fs.Stat(rawDist, "dist/index.html"); errors.Is(err, fs.ErrNotExist) {
		return fs.Sub(rawDist, "unbuilt")
	}
	return fs.Sub(rawDist, "dist")
}
