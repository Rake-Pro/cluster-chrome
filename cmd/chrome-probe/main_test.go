package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang.org/x/net/websocket"
)

const cannedDesktop = `{"webdriver":false,"screen":{"width":1920,"height":1080,"colorDepth":24,"availWidth":1920,"availHeight":1056},
"input":{"pointer":"fine","anyPointer":"fine","hover":"hover"},
"audio":{"outputs":1,"context":"running"}}`

const cannedInsecure = `{"webdriver":false,"audio":{"outputs":null,"context":"running"}}`

const canned = `{"webdriver":false,"userAgent":"UA","platform":"Linux x86_64","languages":["en-US"],
"hardwareConcurrency":8,"deviceMemory":8,"screen":{"width":1920,"height":1080,"colorDepth":24,"availWidth":1920,"availHeight":1080},
"input":{"pointer":"none","anyPointer":"none","hover":"none"},
"audio":{"outputs":0,"context":"suspended"},
"webgl":{"vendor":"Google Inc.","renderer":"ANGLE (x)","unmaskedVendor":"Google Inc. (Intel)","unmaskedRenderer":"ANGLE (Intel, Mesa)"},
"plugins":5,"timezone":"UTC"}`

func fakeChrome(t *testing.T) *httptest.Server {
	t.Helper()
	return fakeChromeWith(t, canned)
}

func fakeChromeWith(t *testing.T, value string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	var srv *httptest.Server
	mux.HandleFunc("/json/version", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"Browser": "Chrome/test", "User-Agent": "UA",
			"webSocketDebuggerUrl": "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/page/1"})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		ws := "ws" + strings.TrimPrefix(srv.URL, "http") + "/devtools/page/1"
		json.NewEncoder(w).Encode([]map[string]string{{"type": "page", "webSocketDebuggerUrl": ws}})
	})
	handler := func(c *websocket.Conn) {
		for {
			var req struct {
				ID     int    `json:"id"`
				Method string `json:"method"`
			}
			if websocket.JSON.Receive(c, &req) != nil {
				return
			}
			result := map[string]any{}
			if req.Method == "Runtime.evaluate" {
				result = map[string]any{"result": map[string]any{"type": "object", "value": json.RawMessage(value)}}
			}
			if req.Method == "SystemInfo.getInfo" {
				result = map[string]any{"gpu": map[string]any{"auxAttributes": map[string]any{"glRenderer": "ANGLE (Mesa, llvmpipe (LLVM 19.1.7, 256 bits), OpenGL 4.5)"}}}
			}
			websocket.JSON.Send(c, map[string]any{"id": req.ID, "result": result})
			if req.Method == "Page.navigate" {
				websocket.JSON.Send(c, map[string]any{"method": "Page.loadEventFired", "params": map[string]any{}})
			}
		}
	}
	// Like Chrome 111+ without --remote-allow-origins: any Origin header is refused.
	mux.Handle("/devtools/page/1", websocket.Server{
		Handler: handler,
		Handshake: func(_ *websocket.Config, r *http.Request) error {
			if r.Header.Get("Origin") != "" {
				return errors.New("origin rejected")
			}
			return nil
		},
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestRunParsesResult(t *testing.T) {
	srv := fakeChrome(t)
	var out, errb bytes.Buffer
	if code := run([]string{"-devtools", srv.URL}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, errb.String())
	}
	var rep report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("stdout not JSON: %v", err)
	}
	if rep.Webdriver == nil || *rep.Webdriver || rep.HardwareConcurrency != 8 || rep.Screen.Width != 1920 {
		t.Errorf("unexpected report: %+v", rep)
	}
	if !strings.Contains(errb.String(), "webdriver=false") {
		t.Errorf("summary missing webdriver=false: %s", errb.String())
	}
}

func TestRunNavigate(t *testing.T) {
	srv := fakeChrome(t)
	var out, errb bytes.Buffer
	args := []string{"-devtools", srv.URL, "-url", "http://example.test/", "-json=false"}
	if code := run(args, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "webdriver: false") {
		t.Errorf("missing key: value line: %s", out.String())
	}
}

func TestExpectWebdriverMismatch(t *testing.T) {
	srv := fakeChrome(t)
	var out, errb bytes.Buffer
	if code := run([]string{"-devtools", srv.URL, "-expect-webdriver=true"}, &out, &errb); code != 2 {
		t.Fatalf("exit %d, want 2; stderr: %s", code, errb.String())
	}
}

func TestDesktopAssertions(t *testing.T) {
	for _, tc := range []struct {
		name, value string
		args        []string
		code        int
	}{
		{"desktop ok", cannedDesktop, []string{"-expect-panel=true", "-expect-audio-output=true"}, 0},
		{"desktop, panel not expected", cannedDesktop, []string{"-expect-panel=false"}, 2},
		{"desktop, audio not expected", cannedDesktop, []string{"-expect-audio-output=false"}, 2},
		{"bare ok", canned, []string{"-expect-panel=false", "-expect-audio-output=false"}, 0},
		{"bare, panel expected", canned, []string{"-expect-panel=true"}, 2},
		{"bare, audio expected", canned, []string{"-expect-audio-output=true"}, 2},
		{"device but context not running", strings.Replace(cannedDesktop, "running", "suspended", 1),
			[]string{"-expect-audio-output=true"}, 2},
		{"insecure page", cannedInsecure, []string{"-expect-audio-output=false"}, 2},
		{"mouse ok", cannedDesktop, []string{"-expect-pointer=fine"}, 0},
		{"mouse, none expected", cannedDesktop, []string{"-expect-pointer=none"}, 2},
		{"no pointer ok", canned, []string{"-expect-pointer=none"}, 0},
		{"no pointer, mouse expected", canned, []string{"-expect-pointer=fine"}, 2},
		{"fine pointer that cannot hover", strings.Replace(cannedDesktop, `"hover":"hover"`, `"hover":"none"`, 1),
			[]string{"-expect-pointer=fine"}, 2},
		{"bad pointer value", canned, []string{"-expect-pointer=true"}, 1},
		{"bad value", canned, []string{"-expect-panel=maybe"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeChromeWith(t, tc.value)
			var out, errb bytes.Buffer
			if code := run(append([]string{"-devtools", srv.URL}, tc.args...), &out, &errb); code != tc.code {
				t.Fatalf("exit %d, want %d; stderr: %s", code, tc.code, errb.String())
			}
		})
	}
}

func TestPrintLinesDesktop(t *testing.T) {
	srv := fakeChromeWith(t, cannedDesktop)
	var out, errb bytes.Buffer
	if code := run([]string{"-devtools", srv.URL, "-json=false"}, &out, &errb); code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, errb.String())
	}
	for _, want := range []string{"screen: 1920x1080 depth 24\n", "screen.available: 1920x1056\n", "audio.outputs: 1\n", "audio.context: running\n",
		"input.pointer: fine\n", "input.anyPointer: fine\n", "input.hover: hover\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in:\n%s", want, out.String())
		}
	}
}

func TestRendererClass(t *testing.T) {
	for renderer, want := range map[string]string{
		"": "none",
		"ANGLE (AMD, AMD Radeon Graphics (radeonsi, renoir, ACO, DRM 3.64, 7.0.0), OpenGL 4.6)":        "gl-hardware",
		"ANGLE (Intel, Mesa Intel(R) UHD Graphics 630 (CFL GT2), OpenGL ES 3.2 Mesa 25.0.7)":           "gl-hardware",
		"ANGLE (AMD, Vulkan 1.4.305 (AMD Radeon Graphics (RADV RENOIR) (0x00001638)), radv)":           "vulkan",
		"ANGLE (AMD, zink Vulkan 1.4(AMD Radeon Graphics (RADV RENOIR) (MESA_RADV)), OpenGL 4.6)":      "vulkan",
		"ANGLE (Mesa, llvmpipe (LLVM 19.1.7, 256 bits), OpenGL 4.5)":                                   "software",
		"ANGLE (Mesa, Vulkan 1.4.305 (llvmpipe (LLVM 19.1.7, 256 bits) (0x00000000)), llvmpipe)":       "software",
		"ANGLE (Google, Vulkan 1.3.0 (SwiftShader Device (Subzero) (0x0000C0DE)), SwiftShader driver)": "software",
		"ANGLE (x)": "other",
	} {
		if got := rendererClass(renderer); got != want {
			t.Errorf("rendererClass(%q) = %q, want %q", renderer, got, want)
		}
	}
}

func TestExpectRenderer(t *testing.T) {
	hw := strings.Replace(canned, "ANGLE (Intel, Mesa)", "ANGLE (Intel, Mesa Intel(R) Graphics, OpenGL 4.6)", 1)
	for _, tc := range []struct {
		name, value string
		args        []string
		code        int
	}{
		{"hardware ok", hw, []string{"-expect-renderer=gl-hardware"}, 0},
		{"hardware, software expected", hw, []string{"-expect-renderer=software"}, 2},
		{"no context", cannedDesktop, []string{"-expect-renderer=none"}, 0},
		{"no context, hardware expected", cannedDesktop, []string{"-expect-renderer=gl-hardware"}, 2},
		{"bad value", hw, []string{"-expect-renderer=gpu"}, 1},
		{"browser information ok", hw, []string{"-browser-gpu", "-expect-renderer=software"}, 0},
		{"browser information mismatch", hw, []string{"-browser-gpu", "-expect-renderer=gl-hardware"}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := fakeChromeWith(t, tc.value)
			var out, errb bytes.Buffer
			if code := run(append([]string{"-devtools", srv.URL}, tc.args...), &out, &errb); code != tc.code {
				t.Fatalf("exit %d, want %d; stderr: %s", code, tc.code, errb.String())
			}
		})
	}
}

func TestConnectionError(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"-devtools", "http://127.0.0.1:1", "-timeout", "2s"}, &out, &errb); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
}
