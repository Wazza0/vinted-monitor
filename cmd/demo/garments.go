package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

// garmentColors pairs a garment fill with the surface it is "photographed" on.
var garmentColors = []struct{ fabric, backdrop string }{
	{"#8a5a3c", "#d9cfc2"},
	{"#2f4858", "#c9d2d3"},
	{"#5b6b4a", "#dcd8cb"},
	{"#b9b3a6", "#6f7d80"},
	{"#7c2f35", "#d6c9c4"},
	{"#3d3f45", "#cfcac0"},
	{"#c9a35c", "#58666a"},
	{"#5f7f9b", "#e0dbd1"},
}

var garmentShapes = map[string]string{
	"tee": `<path d="M62 62 86 50q14 14 28 0l24 12 32 34-22 20-10-8v98H62v-98l-10 8-22-20z"/>`,
	"hoodie": `<path d="M64 74 82 56q18-22 36 0l18 18 26 104-22 6-12-50v76H72v-76l-12 50-22-6z"/>` +
		`<path d="M82 56q18 34 36 0-4 26-18 28-14-2-18-28z" fill="#000" opacity=".22"/>` +
		`<path d="M80 164h40l8 26H72z" fill="#000" opacity=".14"/>`,
	"jacket": `<path d="M62 66 84 52h32l22 14 26 112-22 6-12-54v84H70v-84l-12 54-22-6z"/>` +
		`<path d="M84 52l16 24 16-24 8 6-20 30h-8L76 58z" fill="#000" opacity=".25"/>` +
		`<path d="M99 84h2v130h-2zM76 150h16v22H76zM108 150h16v22h-16z" fill="#000" opacity=".2"/>`,
	"jeans": `<path d="M66 46h68l12 172h-32l-14-108-14 108H54z"/>` +
		`<path d="M66 46h68l1 10H65zM99 56h2v40h-2zM72 58q4 14 18 14v3q-20 0-22-17zM128 58q-4 14-18 14v3q20 0 22-17z" fill="#000" opacity=".22"/>`,
	"shoe": `<path d="M28 158q0-44 20-52l22 14q14 22 52 28 38 4 48 20v12H28z"/>` +
		`<path d="M26 176h146v10q0 6-8 6H34q-8 0-8-8z" fill="#f4f1ea"/>` +
		`<path d="M72 126l14-8 4 4-14 9zM84 138l14-8 4 4-14 8zM98 146l13-7 4 4-12 7z" fill="#f4f1ea" opacity=".85"/>`,
	"bag": `<path d="M52 104h96l10 96q0 10-10 10H52q-10 0-10-10z"/>` +
		`<path d="M70 104q0-48 30-48t30 48h-8q0-40-22-40t-22 40z"/>` +
		`<path d="M50 104h100l-6 46q-44 18-88 0z" fill="#000" opacity=".2"/><circle cx="100" cy="158" r="5" fill="#e6d3a3"/>`,
}

func serveGarment(w http.ResponseWriter, r *http.Request) {
	kind, rest, _ := strings.Cut(strings.TrimSuffix(r.PathValue("file"), ".svg"), "-")
	idx, err := strconv.Atoi(rest)
	shape, ok := garmentShapes[kind]
	if err != nil || !ok || idx < 0 || idx >= len(garmentColors) {
		http.NotFound(w, r)
		return
	}
	c := garmentColors[idx]
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "max-age=3600")
	fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 200 250">`+
		`<rect width="200" height="250" fill="%s"/><path d="M0 214h200v36H0z" fill="#000" opacity=".06"/>`+
		`<g transform="translate(0 6)" fill="#000" opacity=".12">%s</g><g fill="%s">%s</g></svg>`,
		c.backdrop, shape, c.fabric, shape)
}
