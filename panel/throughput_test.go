package main

import (
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"psi-panel/quality"
	"strings"
	"testing"
	"time"
)

func TestSlowDiagnosticResponseDeadline(t *testing.T) {
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeProbeResult(w, r.URL.Query().Get("mode"), func() probeResult {
			time.Sleep(100 * time.Millisecond)
			return probeResult{OK: true, LatencyMs: 100}
		})
	}))
	s.Config.WriteTimeout = 30 * time.Millisecond
	s.Start()
	defer s.Close()
	resp, err := http.Get(s.URL + "?mode=download")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result probeResult
	if err = json.NewDecoder(resp.Body).Decode(&result); err != nil || !result.OK {
		t.Fatalf("slow diagnostic response %+v %v", result, err)
	}
	// Ordinary endpoints retain their original server write deadline.
	resp, err = http.Get(s.URL + "?mode=real")
	if err == nil {
		defer resp.Body.Close()
		if err = json.NewDecoder(resp.Body).Decode(&result); err == nil {
			t.Fatal("unrelated response deadline weakened")
		}
	}
}
func TestManualResultOmitsUnverifiedNativeRoute(t *testing.T) {
	for _, aggregate := range []bool{false, true} {
		b, err := json.Marshal(throughputResult{Direction: quality.Download, Aggregate: aggregate, ProxyProtocol: "socks"})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "coreProtocol") || strings.Contains(string(b), "\"region\"") {
			t.Fatal("unverified native route reported")
		}
		var out throughputResult
		if err = json.Unmarshal(b, &out); err != nil || out.Aggregate != aggregate || out.Direction != quality.Download {
			t.Fatal("missing mode identity")
		}
	}
}
func TestTelegramHelpMarkup(t *testing.T) {
	d := xml.NewDecoder(strings.NewReader("<root>" + tgHelp + "</root>"))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if e, ok := tok.(xml.StartElement); ok {
			switch e.Name.Local {
			case "root", "b", "i", "code":
			default:
				t.Fatalf("invalid Telegram tag %s", e.Name.Local)
			}
		}
	}
}
