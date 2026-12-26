// Package extension embeds the Manifest V3 Chrome extension sources so the
// Vinted Monitor Hub can serve a fresh, self-contained .zip download without
// an external build toolchain.
package extension

import (
	"archive/zip"
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

//go:embed manifest.json background.js bridge.js popup.html popup.js icons/*.png
var Files embed.FS

// ManifestInfo summarizes metadata parsed from manifest.json.
type ManifestInfo struct {
	Name            string `json:"name"`
	Version         string `json:"version"`
	Description     string `json:"description"`
	MarketsCount    int    `json:"markets_count"`
	ManifestVersion int    `json:"manifest_version"`
}

// Info parses and returns the embedded extension's manifest metadata.
func Info() (ManifestInfo, error) {
	raw, err := Files.ReadFile("manifest.json")
	if err != nil {
		return ManifestInfo{}, fmt.Errorf("read embedded manifest.json: %w", err)
	}
	var m struct {
		Name            string   `json:"name"`
		Version         string   `json:"version"`
		Description     string   `json:"description"`
		ManifestVersion int      `json:"manifest_version"`
		HostPermissions []string `json:"host_permissions"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return ManifestInfo{}, fmt.Errorf("parse embedded manifest.json: %w", err)
	}
	markets := 0
	for _, perm := range m.HostPermissions {
		if strings.HasPrefix(perm, "https://www.vinted.") {
			markets++
		}
	}
	return ManifestInfo{
		Name:            m.Name,
		Version:         m.Version,
		Description:     m.Description,
		MarketsCount:    markets,
		ManifestVersion: m.ManifestVersion,
	}, nil
}

// BuildZip dynamically archives all embedded extension files into a ready-to-load zip bundle.
func BuildZip() ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	var paths []string
	err := fs.WalkDir(Files, ".", func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk embedded extension files: %w", err)
	}
	slices.Sort(paths)

	for _, p := range paths {
		data, err := Files.ReadFile(p)
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", p, err)
		}
		fw, err := zw.Create(path.Clean(p))
		if err != nil {
			return nil, fmt.Errorf("create zip entry %q: %w", p, err)
		}
		if _, err := fw.Write(data); err != nil {
			return nil, fmt.Errorf("write zip entry %q: %w", p, err)
		}
	}
	if err := zw.Close(); err != nil {
		return nil, fmt.Errorf("close zip archive: %w", err)
	}
	return buf.Bytes(), nil
}
