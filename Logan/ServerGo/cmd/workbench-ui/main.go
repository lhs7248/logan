// Command workbench-ui serves the standalone client and its same-origin API proxy.
package main

import (
	"flag"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"time"

	"logan/servergo/internal/workbenchui"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:8092", "frontend listen address")
	api := flag.String("api", "http://127.0.0.1:8093", "workbench API origin")
	flag.Parse()
	target, err := url.Parse(*api)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" || target.User != nil || (target.Path != "" && target.Path != "/") || target.RawQuery != "" || target.Fragment != "" {
		log.Fatal("-api requires an HTTP(S) origin without credentials or path")
	}
	target.Path = ""
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
		req.SetURL(target)
		req.SetXForwarded()
	}}
	mux := http.NewServeMux()
	mux.Handle("/logan-web/api/workbench/v1/", proxy)
	mux.Handle("/", workbenchui.Handler())
	server := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, ReadTimeout: 45 * time.Second, WriteTimeout: 60 * time.Second}
	log.Fatal(server.ListenAndServe())
}
