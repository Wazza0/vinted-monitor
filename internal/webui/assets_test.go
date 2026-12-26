package webui

import (
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"testing"
)

func readAssets(t *testing.T) (html, icons string, scripts map[string]string) {
	t.Helper()
	srv, _, _, _ := newTestServer(t, "")
	scripts = make(map[string]string)
	err := fs.WalkDir(srv.assetsSub, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(srv.assetsSub, name)
		switch {
		case name == "index.html":
			html = string(data)
		case name == "icons.svg":
			icons = string(data)
		case path.Ext(name) == ".js":
			scripts[name] = string(data)
		}
		return err
	})
	if err != nil || html == "" || icons == "" || len(scripts) == 0 {
		t.Fatalf("read embedded assets: err=%v, %d scripts", err, len(scripts))
	}
	return html, icons, scripts
}

func captures(re, text string) []string {
	var out []string
	for _, m := range regexp.MustCompile(re).FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out
}

// The UI has no build step, so nothing else notices a renamed ID, icon, or file.
func TestAssetReferencesResolve(t *testing.T) {
	html, icons, scripts := readAssets(t)

	ids := make(map[string]int)
	for _, id := range captures(`\sid="([^"]+)"`, html) {
		if ids[id]++; ids[id] == 2 {
			t.Errorf("index.html uses id %q more than once", id)
		}
	}
	built := make(map[string]bool) // IDs that scripts create at runtime.
	for _, src := range scripts {
		for _, id := range captures(`\bid: "([\w-]+)"`, src) {
			built[id] = true
		}
	}
	for _, id := range captures(`\s(?:for|form|list|aria-labelledby|aria-controls|popovertarget)="([^" ]+)"`, html) {
		if ids[id] == 0 && !built[id] {
			t.Errorf("index.html refers to missing id %q", id)
		}
	}

	symbols := make(map[string]bool)
	for _, id := range captures(`<symbol[^>]*\sid="([^"]+)"`, icons) {
		symbols[id] = true
	}
	for _, id := range captures(`icons\.svg#([\w-]+)`, html) {
		if !symbols[id] {
			t.Errorf("index.html uses missing icon %q", id)
		}
	}

	for name, src := range scripts {
		for _, id := range captures(`\$\("([\w-]+)"\)`, src) {
			if ids[id] == 0 && !built[id] {
				t.Errorf("%s looks up missing id %q", name, id)
			}
		}
		for _, id := range captures(`\bicon\("([\w-]+)"`, src) {
			if !symbols[id] {
				t.Errorf("%s uses missing icon %q", name, id)
			}
		}
		for _, dep := range captures(`from "\./([^"]+)"`, src) {
			if _, ok := scripts[dep]; !ok {
				t.Errorf("%s imports missing module %q", name, dep)
			}
		}
	}
}

// The Content-Security-Policy blocks all of these at runtime; this fails sooner and louder.
func TestAssetsAreSelfContained(t *testing.T) {
	html, _, scripts := readAssets(t)

	for name, re := range map[string]string{
		"inline style":        `<[^>]+\sstyle=`,
		"style element":       `<style[\s>]`,
		"inline event":        `<[^>]+\son\w+="`,
		"inline script":       `<script(?:\s[^>]*)?>[^<]`,
		"external script/css": `<(?:script|link|img)[^>]+(?:src|href)="(?:https?:)?//`,
	} {
		if m := regexp.MustCompile(re).FindString(html); m != "" {
			t.Errorf("index.html has %s: %s", name, m)
		}
	}
	for name, src := range scripts {
		if m := regexp.MustCompile(`\.(?:innerHTML|outerHTML)\s*=|insertAdjacentHTML|document\.write|\beval\(|new Function`).FindString(src); m != "" {
			t.Errorf("%s uses %q; listing text comes from strangers, so build DOM nodes with h() instead", name, m)
		}
		if m := regexp.MustCompile(`from "https?:|import\("https?:`).FindString(src); m != "" {
			t.Errorf("%s loads remote code: %s", name, m)
		}
	}
}

func TestAssetTypesAndSecurityHeaders(t *testing.T) {
	srv, _, _, _ := newTestServer(t, "")
	h := srv.Handler()

	for file, want := range map[string]string{
		"styles.css": "text/css", "app.js": "text/javascript", "icons.svg": "image/svg+xml",
	} {
		rec := doReq(t, h, http.MethodGet, "/assets/"+file, "", nil)
		if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), want) {
			t.Errorf("/assets/%s: %d %q, want %s", file, rec.Code, rec.Header().Get("Content-Type"), want)
		}
	}
	for _, file := range []string{"missing.js", "index.html", "..%2fserver.go"} {
		if rec := doReq(t, h, http.MethodGet, "/assets/"+file, "", nil); rec.Code != http.StatusNotFound {
			t.Errorf("/assets/%s = %d, want 404", file, rec.Code)
		}
	}

	for _, p := range []string{"/", "/api/health", "/assets/app.js"} {
		head := doReq(t, h, http.MethodGet, p, "", nil).Header()
		csp := head.Get("Content-Security-Policy")
		if !strings.Contains(csp, "default-src 'self'") || strings.Contains(csp, "unsafe-") || !strings.Contains(csp, "frame-ancestors 'none'") {
			t.Errorf("GET %s Content-Security-Policy = %q", p, csp)
		}
		if head.Get("X-Content-Type-Options") != "nosniff" || head.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("GET %s is missing security headers: %v", p, head)
		}
	}
}
