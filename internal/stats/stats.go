// Package stats reports host health for /stats: memory, disk, load average,
// uptime, and (best-effort) CPU temperature. Reads directly from /proc and
// /sys — no external library. Inside the container these still show the
// host's memory, load and uptime; disk is the container's root filesystem.
package stats

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Report struct {
	MemTotalMB, MemUsedMB   float64
	DiskTotalGB, DiskUsedGB float64
	Load1, Load5, Load15    float64
	TempC                   float64
	HasTemp                 bool
	Uptime                  time.Duration
}

func Collect(diskPaths []string) Report {
	r := Report{}
	r.MemTotalMB, r.MemUsedMB = readMemInfo()
	r.Load1, r.Load5, r.Load15 = readLoadAvg()
	r.Uptime = readUptime()
	r.TempC, r.HasTemp = readTemp()

	for _, p := range diskPaths {
		total, used, err := diskUsage(p)
		if err == nil {
			r.DiskTotalGB += total
			r.DiskUsedGB += used
		}
	}
	return r
}

func readMemInfo() (totalMB, usedMB float64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()

	vals := map[string]float64{}
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		key := strings.TrimSuffix(fields[0], ":")
		kb, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			continue
		}
		vals[key] = kb
	}
	total := vals["MemTotal"]
	avail := vals["MemAvailable"]
	return total / 1024, (total - avail) / 1024
}

func readLoadAvg() (l1, l5, l15 float64) {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, 0, 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 3 {
		return 0, 0, 0
	}
	l1, _ = strconv.ParseFloat(fields[0], 64)
	l5, _ = strconv.ParseFloat(fields[1], 64)
	l15, _ = strconv.ParseFloat(fields[2], 64)
	return
}

func readUptime() time.Duration {
	data, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(data))
	if len(fields) < 1 {
		return 0
	}
	secs, _ := strconv.ParseFloat(fields[0], 64)
	return time.Duration(secs) * time.Second
}

// readTemp tries a few common thermal-zone paths; CPU temperature exposure
// varies a lot by board/kernel, so this is best-effort.
func readTemp() (float64, bool) {
	candidates := []string{
		"/sys/class/thermal/thermal_zone0/temp",
		"/sys/class/thermal/thermal_zone1/temp",
	}
	for _, path := range candidates {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		milliC, err := strconv.ParseFloat(strings.TrimSpace(string(data)), 64)
		if err != nil {
			continue
		}
		return milliC / 1000, true
	}
	return 0, false
}

func diskUsage(path string) (totalGB, usedGB float64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	blockSize := float64(stat.Bsize)
	totalBytes := float64(stat.Blocks) * blockSize
	freeBytes := float64(stat.Bfree) * blockSize
	const gb = 1024 * 1024 * 1024
	return totalBytes / gb, (totalBytes - freeBytes) / gb, nil
}

func (r Report) Format() string {
	var b strings.Builder
	fmt.Fprintf(&b, "💾 Memory: %.0f / %.0f MB\n", r.MemUsedMB, r.MemTotalMB)
	fmt.Fprintf(&b, "💿 Disk: %.1f / %.1f GB\n", r.DiskUsedGB, r.DiskTotalGB)
	fmt.Fprintf(&b, "📈 Load: %.2f, %.2f, %.2f\n", r.Load1, r.Load5, r.Load15)
	if r.HasTemp {
		fmt.Fprintf(&b, "🌡️ Temp: %.1f°C\n", r.TempC)
	}
	fmt.Fprintf(&b, "⏱️ Uptime: %s", formatDuration(r.Uptime))
	return b.String()
}

func formatDuration(d time.Duration) string {
	days := int(d.Hours()) / 24
	hours := int(d.Hours()) % 24
	mins := int(d.Minutes()) % 60
	if days > 0 {
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	}
	return fmt.Sprintf("%dh %dm", hours, mins)
}
