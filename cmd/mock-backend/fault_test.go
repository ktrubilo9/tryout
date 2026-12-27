package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFaultFromEnv(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want faultConfig
	}{
		{name: "no fault", env: map[string]string{}, want: faultConfig{}},
		{name: "drop", env: map[string]string{"DROP_REQUESTS": "true"}, want: faultConfig{drop: true}},
		{
			name: "status defaults to every request",
			env:  map[string]string{"FAIL_STATUS": "500"},
			want: faultConfig{status: 500, percent: 100},
		},
		{
			name: "status with a percent",
			env:  map[string]string{"FAIL_STATUS": "503", "FAIL_PERCENT": "10"},
			want: faultConfig{status: 503, percent: 10},
		},
		{
			name: "zero percent never fails",
			env:  map[string]string{"FAIL_STATUS": "500", "FAIL_PERCENT": "0"},
			want: faultConfig{status: 500, percent: 0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := faultFromEnv(func(key string) string { return tt.env[key] })
			if err != nil {
				t.Fatalf("faultFromEnv: %v", err)
			}
			if got != tt.want {
				t.Fatalf("fault = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestFaultFromEnvRejectsBadValues(t *testing.T) {
	for _, env := range []map[string]string{
		{"DROP_REQUESTS": "yes"},
		{"FAIL_STATUS": "200"},
		{"FAIL_STATUS": "abc"},
		{"FAIL_PERCENT": "101"},
		{"FAIL_PERCENT": "10"},
	} {
		if _, err := faultFromEnv(func(key string) string { return env[key] }); err == nil {
			t.Fatalf("faultFromEnv(%v) succeeded", env)
		}
	}
}

func TestFaultRolls(t *testing.T) {
	fault := faultConfig{status: 500, percent: 10}
	if !fault.fails(0) || !fault.fails(9) {
		t.Fatal("rolls below the percent should fail")
	}
	if fault.fails(10) || fault.fails(99) {
		t.Fatal("rolls at or above the percent should succeed")
	}
	if (faultConfig{}).fails(0) {
		t.Fatal("a version with no fault failed a request")
	}
	if (faultConfig{status: 500, percent: 0}).fails(0) {
		t.Fatal("zero percent failed a request")
	}
}

func TestServeRoot(t *testing.T) {
	ok := httptest.NewRecorder()
	serveRoot(ok, faultConfig{}, 0, "app-trial")
	if ok.Code != http.StatusOK || !strings.Contains(ok.Body.String(), "app-trial") {
		t.Fatalf("healthy root = %d %q", ok.Code, ok.Body.String())
	}

	failed := httptest.NewRecorder()
	serveRoot(failed, faultConfig{status: 500, percent: 100}, 50, "app-trial")
	if failed.Code != http.StatusInternalServerError {
		t.Fatalf("failing root = %d, want 500", failed.Code)
	}

	spared := httptest.NewRecorder()
	serveRoot(spared, faultConfig{status: 500, percent: 10}, 10, "app-trial")
	if spared.Code != http.StatusOK {
		t.Fatalf("roll outside the percent = %d, want 200", spared.Code)
	}

	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Fatal("a dropped request did not abort the handler")
		}
	}()
	serveRoot(httptest.NewRecorder(), faultConfig{drop: true, status: 500, percent: 100}, 0, "app-trial")
}
