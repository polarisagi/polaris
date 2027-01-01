package pluginspec

import (
	"bytes"
	"encoding/base64"
	"os"
	"path"
	"strings"

	"golang.org/x/net/html"
)

// 仅打包白名单静态资源。页面交给无同源权限的沙箱，宿主不为脚本提供文件服务。
type homeBundle struct {
	dir  *os.Root
	left int64
}

func (b *homeBundle) read(file string) ([]byte, error) {
	info, err := b.dir.Stat(file)
	if err != nil || !info.Mode().IsRegular() || info.Size() > b.left {
		return nil, ErrInvalidPlugin
	}
	raw, err := b.dir.ReadFile(file)
	b.left -= int64(len(raw))
	if err != nil || b.left < 0 {
		return nil, ErrInvalidPlugin
	}
	return raw, nil
}

func bundleHome(dir *os.Root, file string) (string, error) {
	b := homeBundle{dir: dir, left: 10 << 20}
	raw, err := b.read(file)
	if err != nil {
		return "", err
	}
	doc, err := html.Parse(bytes.NewReader(raw))
	if err != nil {
		return "", ErrInvalidPlugin
	}
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode {
			continue
		}
		if node.Data == "base" || node.Data == "iframe" || node.Data == "object" {
			return "", ErrInvalidPlugin
		}
		if err := b.assets(node, path.Dir(file)); err != nil {
			return "", err
		}
	}
	var buf bytes.Buffer
	if html.Render(&buf, doc) != nil {
		return "", ErrInvalidPlugin
	}
	return buf.String(), nil
}

func (b *homeBundle) assets(node *html.Node, base string) error {
	types := map[string]string{".js": "text/javascript", ".mjs": "text/javascript", ".css": "text/css", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".gif": "image/gif", ".svg": "image/svg+xml"}
	for i, a := range node.Attr {
		if node.Data == "meta" && a.Key == "http-equiv" {
			return ErrInvalidPlugin
		}
		if a.Key != "src" && (a.Key != "href" || node.Data != "link") {
			continue
		}
		if strings.HasPrefix(a.Val, "data:") {
			continue
		}
		file := path.Join(base, a.Val)
		typ := types[path.Ext(file)]
		if typ == "" || strings.HasPrefix(a.Val, "/") || strings.ContainsAny(a.Val, "?#%:\\") {
			return ErrInvalidPlugin
		}
		data, err := b.read(file)
		if err != nil {
			return err
		}
		node.Attr[i].Val = "data:" + typ + ";base64," + base64.StdEncoding.EncodeToString(data)
	}
	return nil
}
