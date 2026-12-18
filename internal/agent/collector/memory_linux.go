package collector

import (
	"errors"
	"io/fs"
	"strconv"
	"strings"

	"elohim/internal/shared/agentprotocol"
	"elohim/internal/shared/metrics"
)

const (
	memoryPath      = "proc/meminfo"
	loadAveragePath = "proc/loadavg"
	uptimePath      = "proc/uptime"
	// zfsCachePath holds the statistics of the ARC, ZFS' cache in memory. It
	// exists only where ZFS is loaded.
	zfsCachePath = "proc/spl/kstat/zfs/arcstats"
)

// loadAverageWindows are the first three fields of /proc/loadavg.
var loadAverageWindows = [...]string{"1m", "5m", "15m"}

func (reader *coreReader) loadSamples() []*agentprotocol.MetricSample {
	text, found := reader.requiredText(loadAveragePath)
	if !found {
		return nil
	}
	fields := strings.Fields(text)
	if len(fields) < len(loadAverageWindows) {
		reader.failures.report(loadAveragePath, errMalformed)
		return nil
	}
	samples := make([]*agentprotocol.MetricSample, 0, len(loadAverageWindows))
	for windowIndex, window := range loadAverageWindows {
		load, parseError := strconv.ParseFloat(fields[windowIndex], 64)
		if parseError != nil {
			reader.failures.report(loadAveragePath, errMalformed)
			return nil
		}
		samples = append(samples, labeledCoreSample(metrics.LoadAverage, "window", window, load))
	}
	return samples
}

func (reader *coreReader) uptimeSamples() []*agentprotocol.MetricSample {
	text, found := reader.requiredText(uptimePath)
	if !found {
		return nil
	}
	uptimeText, _, _ := strings.Cut(text, " ")
	uptimeSeconds, parseError := strconv.ParseFloat(uptimeText, 64)
	if parseError != nil {
		reader.failures.report(uptimePath, errMalformed)
		return nil
	}
	return []*agentprotocol.MetricSample{coreSample(metrics.UptimeSeconds, uptimeSeconds)}
}

// memorySamples returns how memory and swap are used. Used, cached and free
// memory add up to the total.
func (reader *coreReader) memorySamples() []*agentprotocol.MetricSample {
	amounts, readError := reader.readMemoryBytes()
	if readError != nil {
		reader.failures.report(memoryPath, readError)
		return nil
	}
	total, free := amounts["MemTotal"], amounts["MemFree"]
	samples := make([]*agentprotocol.MetricSample, 0, 6)
	samples = append(samples,
		coreSample(metrics.MemoryFreeBytes, free),
		coreSample(metrics.MemoryTotalBytes, total),
		coreSample(metrics.SwapUsedBytes, amounts["SwapTotal"]-amounts["SwapFree"]),
		coreSample(metrics.SwapTotalBytes, amounts["SwapTotal"]),
	)
	zfsCache, cacheError := reader.readZFSCacheBytes()
	if cacheError != nil {
		// Without it the cache would count as used.
		reader.failures.report(zfsCachePath, cacheError)
		return samples
	}
	// Cached includes shared memory, which can't be reclaimed. The kernel
	// doesn't read these amounts at one moment, and a part of ZFS' cache can
	// also be in SReclaimable, so the sum is kept within what isn't free.
	cached := amounts["Buffers"] + amounts["Cached"] + amounts["SReclaimable"] - amounts["Shmem"] + zfsCache
	cached = max(0, min(cached, total-free))
	return append(samples, coreSample(metrics.MemoryCachedBytes, cached), coreSample(metrics.MemoryUsedBytes, total-free-cached))
}

// readMemoryBytes returns the amounts memorySamples needs, by their names in
// /proc/meminfo. It's an error if one is missing.
func (reader *coreReader) readMemoryBytes() (map[string]float64, error) {
	amounts := map[string]float64{}
	missing := map[string]struct{}{
		"MemTotal": {}, "MemFree": {}, "Buffers": {}, "Cached": {}, "SReclaimable": {}, "Shmem": {}, "SwapTotal": {}, "SwapFree": {},
	}
	readError := reader.forEachLine(memoryPath, func(line string) bool {
		name, amountText, _ := strings.Cut(line, ":")
		if _, isNeeded := missing[name]; !isNeeded {
			return true
		}
		kibibytes, parseError := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(amountText), " kB"), 10, 64)
		if parseError != nil {
			return false
		}
		amounts[name] = float64(kibibytes) * 1024
		delete(missing, name)
		return true
	})
	if readError != nil {
		return nil, readError
	}
	if len(missing) > 0 {
		return nil, errMalformed
	}
	return amounts, nil
}

// readZFSCacheBytes returns the size of the ARC, which the kernel doesn't
// count as cache, or 0 on a machine without ZFS.
func (reader *coreReader) readZFSCacheBytes() (float64, error) {
	var cacheBytes uint64
	found := false
	readError := reader.forEachLine(zfsCachePath, func(line string) bool {
		// Each line is a name, a type number and a value.
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "size" {
			return true
		}
		size, parseError := strconv.ParseUint(fields[2], 10, 64)
		cacheBytes, found = size, parseError == nil
		return false
	})
	if errors.Is(readError, fs.ErrNotExist) {
		return 0, nil
	}
	if readError != nil {
		return 0, readError
	}
	if !found {
		return 0, errMalformed
	}
	return float64(cacheBytes), nil
}
