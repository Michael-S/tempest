package embed

import (
	"embed"
)

//go:embed *.html
//go:embed *.css
//go:embed shell
//go:embed _dev/*
//go:embed icons/*
var Content embed.FS
