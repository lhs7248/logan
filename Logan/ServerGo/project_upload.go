package main

import (
	"context"
	"net/http"

	"github.com/cloudwego/hertz/pkg/app"
	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"logan/servergo/biz/handler"
	"logan/servergo/internal/workbench"
)

// Presence of a credential selects the project store exclusively, even on failure.
func projectUploads(prefix string, investigation *workbench.Server) app.HandlerFunc {
	upload := func(web bool) app.HandlerFunc {
		return adaptor.HertzHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			investigation.ServeProjectUpload(w, r, web)
		}))
	}
	native, web := upload(false), upload(true)
	return func(ctx context.Context, c *app.RequestContext) {
		path := string(c.Path())
		isWeb := path == prefix+"/logan/web/upload.json"
		if string(c.Method()) != "POST" || (!isWeb && path != prefix+"/logan/upload.json") || len(c.Request.Header.PeekAll("X-Logan-Upload-Token")) == 0 {
			c.Next(ctx)
			return
		}
		c.Abort()
		if investigation == nil {
			handler.Write(c, 503, handler.Failure(503, "Project uploads unavailable"))
		} else if isWeb {
			web(ctx, c)
		} else {
			native(ctx, c)
		}
		if c.Response.StatusCode() != http.StatusOK {
			handler.StopRequestBody(c)
		}
	}
}
