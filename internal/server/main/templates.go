package servermain

import "embed"

// This file contains the embedded server-rendered HTML templates. The template
// sources live in templates/<name>.html; templateSource is the seam parsePage
// callers use so the handlers stay focused on Go code.

//go:embed templates/*.html
var templateFS embed.FS

func templateSource(name string) string {
	b, err := templateFS.ReadFile("templates/" + name + ".html")
	if err != nil {
		panic("servermain: missing embedded template " + name + ": " + err.Error())
	}
	return string(b)
}
