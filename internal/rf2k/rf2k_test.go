package rf2k

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	host := u.Hostname()
	port, _ := strconv.Atoi(u.Port())
	return New(host, port)
}

func TestGetOperateMode(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/operate-mode" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		fmt.Fprint(w, `{"operate_mode":"OPERATE"}`)
	})
	mode, err := c.GetOperateMode()
	if err != nil {
		t.Fatal(err)
	}
	if mode != ModeOperate {
		t.Fatalf("got %q, want %q", mode, ModeOperate)
	}
}

func TestSetOperateMode(t *testing.T) {
	var gotBody string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/operate-mode" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Fatalf("content-type = %q", ct)
		}
		buf := make([]byte, 1024)
		n, _ := r.Body.Read(buf)
		gotBody = string(buf[:n])
		w.WriteHeader(http.StatusOK)
	})
	if err := c.SetOperateMode(ModeStandby); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gotBody, `"operate_mode":"STANDBY"`) {
		t.Fatalf("unexpected request body: %s", gotBody)
	}
}

func TestGetPower(t *testing.T) {
	const body = `{
		"temperature": {"value": 42.5, "unit": "C"},
		"voltage": {"value": 50.1, "unit": "V"},
		"current": {"value": 12.3, "unit": "A"},
		"forward": {"value": 1500, "max_value": 2000, "unit": "W"},
		"reflected": {"value": 10, "max_value": 2000, "unit": "W"},
		"swr": {"value": 1.2, "max_value": 10, "unit": ""}
	}`
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/power" {
			t.Fatalf("unexpected path %s", r.URL.Path)
		}
		fmt.Fprint(w, body)
	})
	p, err := c.GetPower()
	if err != nil {
		t.Fatal(err)
	}
	if p.Forward.Value != 1500 || p.Forward.MaxValue != 2000 || p.Forward.Unit != "W" {
		t.Fatalf("forward = %+v", p.Forward)
	}
	if p.SWR.Value != 1.2 {
		t.Fatalf("swr = %+v", p.SWR)
	}
	if p.Temperature.Value != 42.5 {
		t.Fatalf("temperature = %+v", p.Temperature)
	}
}

func TestGetTuner(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"mode":"AUTO","setup":"LC","L":{"value":3,"unit":""},"C":{"value":7,"unit":""}}`)
	})
	tu, err := c.GetTuner()
	if err != nil {
		t.Fatal(err)
	}
	if tu.Mode != "AUTO" || tu.Setup != "LC" {
		t.Fatalf("tuner = %+v", tu)
	}
	if tu.L == nil || tu.L.Value != 3 {
		t.Fatalf("L = %+v", tu.L)
	}
}

func TestGetAntennasAndSetActive(t *testing.T) {
	var putBody Antenna
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/antennas":
			fmt.Fprint(w, `[
				{"type":"INTERNAL","number":1,"state":"ACTIVE"},
				{"type":"INTERNAL","number":2,"state":"AVAILABLE"},
				{"type":"EXTERNAL","number":1,"state":"DISABLED"}
			]`)
		case r.Method == http.MethodPut && r.URL.Path == "/antennas/active":
			json.NewDecoder(r.Body).Decode(&putBody)
			w.WriteHeader(http.StatusOK)
		default:
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
	})
	ants, err := c.GetAntennas()
	if err != nil {
		t.Fatal(err)
	}
	if len(ants) != 3 || ants[0].State != "ACTIVE" || ants[2].Type != "EXTERNAL" {
		t.Fatalf("antennas = %+v", ants)
	}
	if err := c.SetActiveAntenna(2); err != nil {
		t.Fatal(err)
	}
	if putBody.Type != "INTERNAL" || putBody.Number != 2 {
		t.Fatalf("PUT body = %+v", putBody)
	}
}

func TestErrorResponse(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"status":"CONFLICT","reason":"amplifier is transmitting"}`)
	})
	err := c.SetOperateMode(ModeOperate)
	if err == nil {
		t.Fatal("expected error")
	}
	apiErr, ok := err.(APIError)
	if !ok {
		t.Fatalf("expected APIError, got %T: %v", err, err)
	}
	if apiErr.Reason != "amplifier is transmitting" {
		t.Fatalf("reason = %q", apiErr.Reason)
	}
}

func TestResetError(t *testing.T) {
	called := false
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/error/reset" {
			t.Fatalf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		called = true
		w.WriteHeader(http.StatusOK)
	})
	if err := c.ResetError(); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("handler not called")
	}
}

func TestGetInfo(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"device":"RF2K-S","software_version":{"GUI":3,"controller":7},"custom_device_name":"Shack Amp"}`)
	})
	info, err := c.GetInfo()
	if err != nil {
		t.Fatal(err)
	}
	if info.Device != "RF2K-S" || info.SoftwareVersion.Controller != 7 {
		t.Fatalf("info = %+v", info)
	}
}

func TestDefaultPort(t *testing.T) {
	c := New("192.168.1.50", 0)
	if c.BaseURL != "http://192.168.1.50:8080" {
		t.Fatalf("BaseURL = %q", c.BaseURL)
	}
}
