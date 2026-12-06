package selfupdate

// Verdict U01 (frontier-five round, 2026-11-30): the per-URL transport
// policy (requireTransportSecurity) checks the INITIAL URL only. Neither
// fetchLatest nor httpGet validates REDIRECT hops, so a permitted
// https→http downgrade of the manifest — or of an asset whose hash is
// therefore attacker-chosen — is followed silently. RED shape: any hop
// that downgrades the scheme from https to http must be rejected, including
// loopback targets (the plan-time loopback exemption is for local test
// SERVERS, not for a mid-https-chain downgrade).

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestVerdictU01_RedirectDowngradeRejected(t *testing.T) {
	// Trust the httptest TLS server's self-signed cert without touching
	// production client construction: swap the process-wide default
	// transport for the duration.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	oldTransport := http.DefaultTransport
	http.DefaultTransport = tr
	defer func() { http.DefaultTransport = oldTransport }()

	const manifestJSON = `{"version":"0.4","bins":[],"assets":{}}`
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(manifestJSON))
	}))
	defer plain.Close()

	t.Run("manifest", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/manifest.json", http.StatusFound)
		}))
		defer tlsSrv.Close()

		hooks := &testHooks{releaseURL: tlsSrv.URL}
		if _, err := fetchLatest(hooks, "sfu", "0.3"); err == nil {
			t.Fatal("fetchLatest followed an https→http downgrade redirect; want rejection")
		}
	})

	t.Run("asset", func(t *testing.T) {
		tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, plain.URL+"/asset", http.StatusFound)
		}))
		defer tlsSrv.Close()

		body, err := httpGet(tlsSrv.URL+"/asset", "sfu", "0.3")
		if err == nil {
			body.Close()
			t.Fatal("httpGet followed an https→http downgrade redirect; want rejection")
		}
		if strings.Contains(err.Error(), "download failed") {
			t.Fatalf("asset request reached the plaintext target (status path, not policy): %v", err)
		}
	})
}
