package api

import (
	_ "embed"
)

// IndexHTML contains the embedded single-page HTML application for the Debian repository browser.
//
//go:embed ui/index.html
var IndexHTML string

// AppCSS contains the pre-built minified Tailwind CSS stylesheet for the embedded UI.
//
//go:embed ui/assets/app.css
var AppCSS []byte

// VueJS contains the pinned Vue 3 production build for the embedded UI.
//
//go:embed ui/assets/vue.global.prod.js
var VueJS []byte
