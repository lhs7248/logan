//go:build api_only

package main

import "net/http"

// In split deployments the frontend owns all page and static asset routes.
func registerUI(*http.ServeMux) {}
