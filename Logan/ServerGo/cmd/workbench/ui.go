//go:build !api_only

package main

import (
	"net/http"

	"logan/servergo/internal/workbenchui"
)

func registerUI(mux *http.ServeMux) {
	mux.Handle("/", workbenchui.Handler())
}
