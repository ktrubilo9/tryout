package main

import (
	"fmt"
	"strconv"
	"strings"
)

// faultConfig is how / fails while /health and the other routes still answer.
// A trial can then watch a version that looks healthy.
type faultConfig struct {
	drop    bool
	status  int // 0 means no status fault
	percent int // 0–100; used only when status is set
}

// faultFromEnv reads DROP_REQUESTS, FAIL_STATUS and FAIL_PERCENT.
// An empty FAIL_PERCENT means every request when FAIL_STATUS is set.
// FAIL_PERCENT=0 means none of them. A percent without a status is rejected,
// because it would otherwise do nothing.
func faultFromEnv(getenv func(string) string) (faultConfig, error) {
	var fault faultConfig
	drop := strings.TrimSpace(getenv("DROP_REQUESTS"))
	switch drop {
	case "", "false":
	case "true":
		fault.drop = true
	default:
		return faultConfig{}, fmt.Errorf("DROP_REQUESTS must be true or false")
	}

	statusText := strings.TrimSpace(getenv("FAIL_STATUS"))
	if statusText != "" {
		status, err := strconv.Atoi(statusText)
		if err != nil || status < 400 || status > 599 {
			return faultConfig{}, fmt.Errorf("FAIL_STATUS must be an HTTP status from 400 to 599")
		}
		fault.status = status
	}

	percentText := strings.TrimSpace(getenv("FAIL_PERCENT"))
	switch {
	case percentText == "" && fault.status != 0:
		fault.percent = 100
	case percentText == "":
	default:
		percent, err := strconv.Atoi(percentText)
		if err != nil || percent < 0 || percent > 100 {
			return faultConfig{}, fmt.Errorf("FAIL_PERCENT must be a whole number from 0 to 100")
		}
		if fault.status == 0 {
			return faultConfig{}, fmt.Errorf("FAIL_PERCENT requires FAIL_STATUS")
		}
		fault.percent = percent
	}
	return fault, nil
}

// fails reports whether roll, in 0–99, is one of the requests that answer with status.
func (f faultConfig) fails(roll int) bool {
	if f.status == 0 || f.percent <= 0 {
		return false
	}
	if roll < 0 {
		roll = 0
	}
	return roll < f.percent
}
