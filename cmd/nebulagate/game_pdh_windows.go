package main

import (
	"runtime"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var pdh = windows.NewLazySystemDLL("pdh.dll")

type gpuQuery struct {
	query, engines, memory uintptr
	at                     time.Time
	values                 map[uint32]processGPU
}
type processGPU struct{ threeD, dedicated reading }

func (q *gpuQuery) close() {
	if q.query != 0 {
		pdh.NewProc("PdhCloseQuery").Call(q.query)
	}
	*q = gpuQuery{}
}
func (q *gpuQuery) open() bool {
	if rc, _, _ := pdh.NewProc("PdhOpenQueryW").Call(0, 0, pointer(&q.query)); rc != 0 {
		return false
	}
	add := pdh.NewProc("PdhAddEnglishCounterW")
	for path, out := range map[string]*uintptr{
		`\GPU Engine(*)\Utilization Percentage`:  &q.engines,
		`\GPU Process Memory(*)\Dedicated Usage`: &q.memory,
	} {
		if rc, _, _ := add.Call(q.query, str(path), 0, pointer(out)); rc != 0 {
			*out = 0
		}
	}
	if q.engines == 0 && q.memory == 0 {
		q.close()
		return false
	}
	return true
}

// PDH_FMT_COUNTERVALUE_ITEM_W (Win64). Names point into the same caller-owned buffer.
type counterItem struct {
	name   *uint16
	status uint32
	value  float64
}

func counterArray(counter uintptr, visit func(string, float64)) {
	if counter == 0 {
		return
	}
	get := pdh.NewProc("PdhGetFormattedCounterArrayW")
	var bytes, count uint32
	const formatDouble = 0x200
	rc, _, _ := get.Call(counter, formatDouble, pointer(&bytes), pointer(&count), 0)
	if uint32(rc) != 0x800007d2 || bytes == 0 || bytes > 32<<20 {
		return
	} // PDH_MORE_DATA
	buf := make([]uint64, (bytes+7)/8)
	rc, _, _ = get.Call(counter, formatDouble, pointer(&bytes), pointer(&count), pointer(&buf[0]))
	if rc != 0 || uintptr(count)*unsafe.Sizeof(counterItem{}) > uintptr(len(buf))*8 {
		return
	}
	for _, item := range unsafe.Slice((*counterItem)(unsafe.Pointer(&buf[0])), count) {
		if item.status <= 1 && item.name != nil {
			visit(windows.UTF16PtrToString(item.name), item.value)
		}
	}
	runtime.KeepAlive(buf)
}
func mergeCounter(values map[uint32]processGPU, name string, value float64, engine bool) {
	name = strings.ToLower(name)
	if !strings.HasPrefix(name, "pid_") || !measured(value).valid {
		return
	}
	id, _, ok := strings.Cut(name[4:], "_")
	n, err := strconv.ParseUint(id, 10, 32)
	if !ok || err != nil || n == 0 {
		return
	}
	pid := uint32(n)
	v := values[pid]
	if engine {
		base, _, _ := strings.Cut(name, "#")
		if !strings.HasSuffix(base, "_engtype_3d") {
			return
		}
		// Parallel engines can overlap; use the busiest 3D engine, not their sum.
		v.threeD = measured(max(value, v.threeD.value))
	} else {
		v.dedicated = measured(v.dedicated.value + value)
	}
	values[pid] = v
}
func (q *gpuQuery) collect(now time.Time) map[uint32]processGPU {
	if now.Sub(q.at) < time.Second {
		return q.values
	}
	q.at, q.values = now, nil
	if q.query == 0 && !q.open() {
		return nil
	}
	if rc, _, _ := pdh.NewProc("PdhCollectQueryData").Call(q.query); rc != 0 {
		q.close()
		return nil
	}
	q.values = make(map[uint32]processGPU)
	counterArray(q.engines, func(name string, v float64) { mergeCounter(q.values, name, v, true) })
	counterArray(q.memory, func(name string, v float64) { mergeCounter(q.values, name, v, false) })
	return q.values
}
