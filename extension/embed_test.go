package extension

import (
	"archive/zip"
	"bytes"
	"testing"

	"github.com/Wazza0/vinted-monitor/internal/vinted"
)

func TestExtensionManifestCoversAllMarketsAndZipsCleanly(t *testing.T) {
	info, err := Info()
	if err != nil {
		t.Fatalf("Info(): %v", err)
	}
	if info.ManifestVersion != 3 || info.Version == "" {
		t.Fatalf("unexpected manifest info: %+v", info)
	}
	expectedMarkets := len(vinted.SupportedMarketCodes())
	if info.MarketsCount != expectedMarkets {
		t.Fatalf("expected extension host_permissions for all %d markets, got %d", expectedMarkets, info.MarketsCount)
	}

	archive, err := BuildZip()
	if err != nil {
		t.Fatalf("BuildZip(): %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}

	got := make(map[string]bool, len(zr.File))
	for _, f := range zr.File {
		got[f.Name] = true
	}
	for _, req := range []string{
		"manifest.json",
		"background.js",
		"bridge.js",
		"popup.html",
		"popup.js",
		"icons/icon16.png",
		"icons/icon48.png",
		"icons/icon128.png",
	} {
		if !got[req] {
			t.Errorf("missing expected file %q in extension zip (have %v)", req, got)
		}
	}
}
