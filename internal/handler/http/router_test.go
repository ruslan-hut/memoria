package http

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

func TestClientIPNotSpoofable(t *testing.T) {
	const client = "203.0.113.7"
	spoofed := map[string]string{
		"True-Client-IP": "198.51.100.1",
		"X-Real-IP":      "198.51.100.2",
	}

	tests := []struct {
		name       string
		remoteAddr string
		xff        string
	}{
		{"direct, forged XFF", client + ":50000", "198.51.100.3"},
		{"direct, no XFF", client + ":50000", ""},
		{"proxy v4, forged XFF left of appended", "127.0.0.1:40000", "198.51.100.3, " + client},
		{"proxy v6, forged XFF left of appended", "[::1]:40000", "198.51.100.3, " + client},
		{"proxy, loopback hops skipped", "127.0.0.1:40000", "198.51.100.3, " + client + ", 127.0.0.1"},
	}

	router := newTestRouter(&fakeService{}).(*chi.Mux)
	var gotIP, gotRemote string
	router.Get("/test/ip", func(w http.ResponseWriter, r *http.Request) {
		gotIP = middleware.GetClientIP(r.Context())
		gotRemote = r.RemoteAddr
	})

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/test/ip", nil)
			req.RemoteAddr = tt.remoteAddr
			for k, v := range spoofed {
				req.Header.Set(k, v)
			}
			if tt.xff != "" {
				req.Header.Set("X-Forwarded-For", tt.xff)
			}

			router.ServeHTTP(httptest.NewRecorder(), req)

			if gotIP != client {
				t.Errorf("client ip = %q, want %q", gotIP, client)
			}
			if gotRemote != tt.remoteAddr {
				t.Errorf("RemoteAddr = %q, want unchanged %q", gotRemote, tt.remoteAddr)
			}
		})
	}
}
