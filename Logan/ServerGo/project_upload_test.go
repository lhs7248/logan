package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cloudwego/hertz/pkg/common/adaptor"
	"github.com/cloudwego/hertz/pkg/common/ut"
	"logan/servergo/internal/workbench"
	"logan/servergo/internal/workbench/connectors"
)

func TestProjectUploads(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	protocols, err := connectors.NewProtocols(connectors.ProtocolConfig{WebPrivateKey: x509.MarshalPKCS1PrivateKey(key), NativeKey: []byte("0123456789012345"), NativeIV: []byte("0123456789012345")})
	if err != nil {
		t.Fatal(err)
	}
	const token = "upload-secret-000"
	s, err := workbench.Open(workbench.Config{
		Dir: t.TempDir(), Protocols: protocols,
		Projects:   []workbench.Project{{ID: "p"}, {ID: "q"}},
		Tokens:     []workbench.Token{{Token: "reader-secret-000", Actor: "user", Projects: map[string]string{"p": "viewer", "q": "viewer"}}},
		SDKClients: []workbench.SDKClient{{ID: "client", Token: token, ProjectID: "p", AppID: "app", Environment: "test", Platforms: []string{"web", "ios"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	cfg := runtimeConfig(t)
	cfg.Web.Enabled = true
	cfg.Web.Timeout = 5 * time.Second
	a := &application{connections: &connections{}, draining: &atomic.Bool{}, exitWait: cfg.ExitWait}
	h := newUnifiedServer(cfg, nil, nil, a.connections, a.draining, nil, s)
	h.Any(workbench.Base+"/*path", adaptor.HertzHandler(s))
	a.server = h
	cancel, done := startRuntime(t, a, cfg)
	defer func() { cancel(); awaitRuntime(t, done) }()
	client := http.Client{Timeout: 3 * time.Second}
	defer client.CloseIdleConnections()
	native := cfg.ContextPath + "/logan/upload.json"
	web := cfg.ContextPath + "/logan/web/upload.json"
	send := func(method, path, body string, want int, headers ...ut.Header) string {
		t.Helper()
		req, err := http.NewRequest(method, "http://"+cfg.Address+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range headers {
			req.Header.Add(h.Key, h.Value)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s got %d want %d: %s %v", path, resp.StatusCode, want, b, err)
		}
		return string(b)
	}
	post := func(path, body string, want int, headers ...ut.Header) string {
		t.Helper()
		return send("POST", path, body, want, headers...)
	}
	auth := ut.Header{Key: "X-Logan-Upload-Token", Value: token}
	post(native, "file", 501)
	post(web, "{}", 401, auth, auth)
	post(native, "file", 401, ut.Header{Key: auth.Key, Value: ""})
	post(web, "{}", 401, ut.Header{Key: auth.Key, Value: "invalid"})
	post(native, "file", 403, auth, ut.Header{Key: "platform", Value: "1"})
	post(native, "file", 403, auth, ut.Header{Key: "platform", Value: "2"}, ut.Header{Key: "X-Project-ID", Value: "q"})
	post(web, `{"projectId":"q","logArray":"x"}`, 403, auth)
	post(web, `{"environment":"prod","logArray":"x"}`, 403, auth)
	// Synthetic packets test admission and discovery independently of async decryption.
	envelope := url.QueryEscape(`{"v":1,"iv":"x","l":"x","k":"x"}`)
	report := `{"deviceId":"browser","fileDate":"2026-12-01","logArray":"` + envelope + `"}`
	for range 2 {
		result := post(web, report, 200, auth)
		if strings.TrimSpace(result) != `{"code":200,"data":true,"msg":null}` {
			t.Fatal(result)
		}
		result = post(native, "file", 200, auth, ut.Header{Key: "platform", Value: "2"}, ut.Header{Key: "deviceId", Value: "phone"}, ut.Header{Key: "fileDate", Value: "2026-12-01"})
		var response struct {
			Code int
			Data string
		}
		if json.Unmarshal([]byte(result), &response) != nil || response.Code != 200 || response.Data == "" {
			t.Fatal(result)
		}
	}
	for project, want := range map[string]int{"p": 2, "q": 0} {
		r := send("GET", workbench.Base+"/workspace", "", 200, ut.Header{Key: "Authorization", Value: "Bearer reader-secret-000"}, ut.Header{Key: "X-Project-ID", Value: project})
		var out struct {
			Data struct{ Assets, SDKUploads, ParseRuns []workbench.Record }
		}
		if json.Unmarshal([]byte(r), &out) != nil || len(out.Data.Assets) != want || len(out.Data.SDKUploads) != want || len(out.Data.ParseRuns) != want {
			t.Fatal(r)
		}
		for _, a := range out.Data.Assets {
			if a["projectId"] != "p" || a["origin"] != "sdk" || a["app"] != "app" || a["environment"] != "test" {
				t.Fatal(a)
			}
		}
	}
}
