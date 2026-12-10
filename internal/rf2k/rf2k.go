// Package rf2k talks to an RF-KIT RF2K-S HF power amplifier over its
// REST/JSON HTTP API (documented as "RFKIT API", version 0.9.0, at
// https://rf-power.eu/wp-content/uploads/2024/12/RFKIT_api_doc_0_9_0.html).
// All request/response shapes below were extracted from that page's
// embedded OpenAPI schema (the "defs" JS object in its own source), not
// guessed -- but the amplifier's actual network port is unconfirmed: the
// doc's own examples all use localhost:8080, while an unrelated GitHub
// issue discussing this amplifier mentions port 80. DefaultPort below
// follows the doc's own examples. None of this has been verified against
// real hardware.
package rf2k

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DefaultPort is the port used in every example in the RFKIT API doc.
const DefaultPort = 8080

// IntWithUnit is the "IntWithUnit" schema: a plain integer value plus its unit.
type IntWithUnit struct {
	Value int    `json:"value"`
	Unit  string `json:"unit"`
}

// IntWithMaxAndUnit is the "IntWithMaxAndUnit" schema: an integer value, its
// maximum (full-scale) value, and its unit.
type IntWithMaxAndUnit struct {
	Value    int    `json:"value"`
	MaxValue int    `json:"max_value"`
	Unit     string `json:"unit"`
}

// FloatWithUnit is the "FloatWithUnit" schema.
type FloatWithUnit struct {
	Value float64 `json:"value"`
	Unit  string  `json:"unit"`
}

// FloatWithMaxAndUnit is the "FloatWithMaxAndUnit" schema.
type FloatWithMaxAndUnit struct {
	Value    float64 `json:"value"`
	MaxValue float64 `json:"max_value"`
	Unit     string  `json:"unit"`
}

// Power is the "Power" schema, the response of GET /power.
type Power struct {
	Temperature FloatWithUnit       `json:"temperature"`
	Voltage     FloatWithUnit       `json:"voltage"`
	Current     FloatWithUnit       `json:"current"`
	Forward     IntWithMaxAndUnit   `json:"forward"`
	Reflected   IntWithMaxAndUnit   `json:"reflected"`
	SWR         FloatWithMaxAndUnit `json:"swr"`
}

// Tuner is the "Tuner" schema, the response of GET /tuner. The doc marks
// only Mode as required; the rest are presumably absent in modes like
// BYPASS where they would not apply.
type Tuner struct {
	Mode           string       `json:"mode"`            // BYPASS, MANUAL, AUTO_TUNING, AUTO, "false"
	Setup          string       `json:"setup,omitempty"` // "NOT TUNED", BYPASS, CL, LC
	L              *IntWithUnit `json:"L,omitempty"`
	C              *IntWithUnit `json:"C,omitempty"`
	TunedFrequency *IntWithUnit `json:"tuned_frequency,omitempty"`
	SegmentSize    *IntWithUnit `json:"segment_size,omitempty"`
}

// Data is the "Data" schema, the response of GET /data.
type Data struct {
	Band      IntWithUnit `json:"band"`
	Frequency IntWithUnit `json:"frequency"`
	Status    string      `json:"status"`
}

// SoftwareVersion is the "SoftwareVersion" schema.
type SoftwareVersion struct {
	GUI        int `json:"GUI"`
	Controller int `json:"controller"`
}

// Info is the "Info" schema, the response of GET /info.
type Info struct {
	Device           string          `json:"device"`
	SoftwareVersion  SoftwareVersion `json:"software_version"`
	CustomDeviceName string          `json:"custom_device_name"`
}

// Antenna is the "Antenna" schema: either an InternalAntenna (settable,
// number 1-4) or an ExternalAntenna (read-only, number 1-16).
type Antenna struct {
	Type   string `json:"type"` // "INTERNAL" or "EXTERNAL"
	Number int    `json:"number"`
}

// AntennaWithState is the "AntennaWithState" schema, an Antenna plus its
// current state, as returned by GET /antennas.
type AntennaWithState struct {
	Antenna
	State string `json:"state"` // ACTIVE, AVAILABLE, DISABLED
}

// OperateMode values for GetOperateMode/SetOperateMode.
const (
	ModeOperate = "OPERATE"
	ModeStandby = "STANDBY"
)

// APIError is the "Error" schema, returned by the amplifier on failure
// (e.g. HTTP 400/409) with a non-empty body.
type APIError struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func (e APIError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("rf2k: %s: %s", e.Status, e.Reason)
	}
	return fmt.Sprintf("rf2k: %s", e.Status)
}

// Client talks to one RF2K-S amplifier's REST API.
type Client struct {
	BaseURL string // e.g. "http://192.168.1.50:8080"
	HTTP    *http.Client
}

// New returns a Client for the amplifier reachable at host:port. If port is
// 0, DefaultPort is used.
func New(host string, port int) *Client {
	if port == 0 {
		port = DefaultPort
	}
	return &Client{
		BaseURL: fmt.Sprintf("http://%s:%d", host, port),
		HTTP:    &http.Client{Timeout: 3 * time.Second},
	}
}

func (c *Client) do(method, path string, body, out any) error {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.BaseURL+path, rdr)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var apiErr APIError
		if json.Unmarshal(data, &apiErr) == nil && (apiErr.Status != "" || apiErr.Reason != "") {
			return apiErr
		}
		return fmt.Errorf("rf2k: %s %s: HTTP %d", method, path, resp.StatusCode)
	}
	if out == nil || len(data) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}

// GetOperateMode returns the amplifier's current mode (ModeOperate or ModeStandby).
func (c *Client) GetOperateMode() (string, error) {
	var out struct {
		OperateMode string `json:"operate_mode"`
	}
	if err := c.do(http.MethodGet, "/operate-mode", nil, &out); err != nil {
		return "", err
	}
	return out.OperateMode, nil
}

// SetOperateMode sets the amplifier to ModeOperate or ModeStandby.
func (c *Client) SetOperateMode(mode string) error {
	body := struct {
		OperateMode string `json:"operate_mode"`
	}{OperateMode: mode}
	return c.do(http.MethodPut, "/operate-mode", body, nil)
}

// GetAntennas returns all antennas (internal and external) with their state.
func (c *Client) GetAntennas() ([]AntennaWithState, error) {
	var out []AntennaWithState
	if err := c.do(http.MethodGet, "/antennas", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetActiveAntenna returns the currently selected antenna.
func (c *Client) GetActiveAntenna() (Antenna, error) {
	var out Antenna
	err := c.do(http.MethodGet, "/antennas/active", nil, &out)
	return out, err
}

// SetActiveAntenna selects an internal antenna (1-4). External antennas are
// read-only per the schema and cannot be selected this way.
func (c *Client) SetActiveAntenna(number int) error {
	body := Antenna{Type: "INTERNAL", Number: number}
	return c.do(http.MethodPut, "/antennas/active", body, nil)
}

// GetData returns the amplifier's current band/frequency/status.
func (c *Client) GetData() (Data, error) {
	var out Data
	err := c.do(http.MethodGet, "/data", nil, &out)
	return out, err
}

// GetPower returns the amplifier's live power/SWR/temperature/voltage/current meters.
func (c *Client) GetPower() (Power, error) {
	var out Power
	err := c.do(http.MethodGet, "/power", nil, &out)
	return out, err
}

// GetTuner returns the antenna tuner's current state.
func (c *Client) GetTuner() (Tuner, error) {
	var out Tuner
	err := c.do(http.MethodGet, "/tuner", nil, &out)
	return out, err
}

// GetInfo returns device identification (model, firmware versions).
func (c *Client) GetInfo() (Info, error) {
	var out Info
	err := c.do(http.MethodGet, "/info", nil, &out)
	return out, err
}

// ResetError clears the amplifier's latched error/fault state.
func (c *Client) ResetError() error {
	return c.do(http.MethodPost, "/error/reset", nil, nil)
}

// Tune activates the amplifier's own ATU tune cycle ("POST /api/tune", Nutzer-Wunsch
// 2026-12-10). NOT in the static HTML API doc this package's other endpoints were taken
// from (fetched again to check: that page is generated by openapi-generator and appears to
// omit some endpoints only rendered client-side from its embedded spec) -- taken on faith
// from the user's own live inspection of the RFKIT API explorer, not independently
// confirmed, and not verified against real hardware at all.
func (c *Client) Tune() error {
	return c.do(http.MethodPost, "/api/tune", nil, nil)
}
