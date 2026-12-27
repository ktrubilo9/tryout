// Command mock-backend is the demo server used by Docker Compose.
// It is not part of the proxy. DROP_REQUESTS and FAIL_STATUS apply only to /.
// /health, /work, and /delay still answer, which is how a trial can watch a
// version that looks healthy but fails real traffic.
package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"math/rand"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"sync"
	"time"
)

var serverID string

// mu guards the state changed through the /api/admin endpoints.
var mu sync.Mutex
var cpuWorkers []chan struct{}
var memoryHog [][]byte
var metricsDisabled bool

func init() {
	hostname, _ := os.Hostname()
	serverID = fmt.Sprintf("%s.%d", hostname, rand.Intn(1_000_000))
}

type SystemMetrics struct {
	CpuPercent    float32 `json:"cpu_percent"`
	MemoryPercent float32 `json:"memory_percent"`
}

func writeResponse(w http.ResponseWriter, format string, args ...interface{}) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		log.Printf("Failed to write response: %v", err)
	}
}

// serveRoot answers /, which is the only route a fault applies to.
// Dropping the connection wins over a status, so the two are not combined.
func serveRoot(w http.ResponseWriter, fault faultConfig, roll int, id string) {
	if fault.drop {
		panic(http.ErrAbortHandler)
	}
	if fault.fails(roll) {
		w.WriteHeader(fault.status)
		writeResponse(w, "failed\n")
		return
	}
	writeResponse(w, "%s\n", id)
}

// work burns a fixed amount of CPU, unlike /delay, which only waits.
func work(rounds int) {
	sum := sha256.Sum256([]byte(serverID))
	for range rounds {
		sum = sha256.Sum256(sum[:])
	}
	runtime.KeepAlive(sum)
}

func main() {
	fault, err := faultFromEnv(os.Getenv)
	if err != nil {
		log.Fatalf("Mock backend fault: %v", err)
	}

	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		serveRoot(w, fault, rand.Intn(100), serverID)
	})

	// Used by the proxy health checker.
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		writeResponse(w, "ok\n")
	})

	// Used by the proxy to collect backend resource metrics.
	http.HandleFunc("/admin/metrics", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		disabled := metricsDisabled
		mu.Unlock()
		if disabled {
			http.NotFound(w, r)
			return
		}
		metrics := SystemMetrics{
			CpuPercent:    systemUsage.cpuPercent(),
			MemoryPercent: systemUsage.memoryPercent(),
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(metrics); err != nil {
			log.Printf("Failed to encode metrics response: %v", err)
		}
	})

	// Simulates a backend that does not report its resource usage.
	http.HandleFunc("/api/admin/metrics", func(w http.ResponseWriter, r *http.Request) {
		enabled := r.URL.Query().Get("enabled") != "false"
		mu.Lock()
		metricsDisabled = !enabled
		mu.Unlock()
		writeResponse(w, "Resource metrics enabled: %t\n", enabled)
	})

	http.HandleFunc("/work", func(w http.ResponseWriter, r *http.Request) {
		rounds, _ := strconv.Atoi(r.URL.Query().Get("rounds"))
		work(min(rounds, 1_000_000))
		writeResponse(w, "%s\n", serverID)
	})

	http.HandleFunc("/api/admin/cpu", func(w http.ResponseWriter, r *http.Request) {
		countStr := r.URL.Query().Get("workers")
		count, _ := strconv.Atoi(countStr)
		if count <= 0 {
			count = 1
		}

		mu.Lock()
		defer mu.Unlock()
		for i := 0; i < count; i++ {
			stop := make(chan struct{})
			cpuWorkers = append(cpuWorkers, stop)

			go func(stop chan struct{}) {
				for {
					select {
					case <-stop:
						return
					default:
						_ = 1 + 1
					}
				}
			}(stop)
		}

		writeResponse(w, "Started %d CPU workers\n", count)
	})

	http.HandleFunc("/api/admin/cpu/stop", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		for _, ch := range cpuWorkers {
			close(ch)
		}
		cpuWorkers = nil
		writeResponse(w, "Stopped all CPU workers\n")
	})

	http.HandleFunc("/api/admin/memory", func(w http.ResponseWriter, r *http.Request) {
		mbStr := r.URL.Query().Get("mb")
		mb, _ := strconv.Atoi(mbStr)
		if mb <= 0 {
			mb = 100
		}

		block := make([]byte, mb*1024*1024)
		for i := range block {
			block[i] = byte(rand.Intn(256))
		}

		mu.Lock()
		memoryHog = append(memoryHog, block)
		mu.Unlock()

		writeResponse(w, "Allocated %d MB memory\n", mb)
	})

	http.HandleFunc("/api/admin/memory/clear", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		memoryHog = nil
		mu.Unlock()
		runtime.GC()
		writeResponse(w, "Cleared allocated memory\n")
	})

	http.HandleFunc("/delay", func(w http.ResponseWriter, r *http.Request) {
		secondsStr := r.URL.Query().Get("seconds")
		if secondsStr == "" {
			secondsStr = "1"
		}
		seconds, err := strconv.Atoi(secondsStr)
		if err != nil {
			seconds = 1
		}
		time.Sleep(time.Duration(seconds) * time.Second)
		writeResponse(w, "%s\n", serverID)
	})

	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":3000"
	}
	if err := http.ListenAndServe(addr, nil); err != nil {
		log.Fatalf("Mock backend server failed: %v", err)
	}
}
