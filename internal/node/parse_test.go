package node

import (
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

func TestParseMeminfo(t *testing.T) {
	got, err := parseMeminfo(strings.NewReader("MemTotal:       16303668 kB\nMemFree:  1000 kB\n" +
		"MemAvailable:   12002400 kB\nBuffers: 2 kB\n"))
	if err != nil || got != (resource.Amount{Total: 16303668 * 1024, Free: 12002400 * 1024}) {
		t.Errorf("parseMeminfo = %+v, %v", got, err)
	}
	for name, bad := range map[string]string{
		"no available":  "MemTotal: 10 kB\n",
		"not a number":  "MemTotal: x kB\nMemAvailable: 1 kB\n",
		"more than all": "MemTotal: 1 kB\nMemAvailable: 2 kB\n",
	} {
		if _, err := parseMeminfo(strings.NewReader(bad)); !errors.Is(err, errFormat) {
			t.Errorf("%s: %v, want errFormat", name, err)
		}
	}
}

func TestParseStatAndCPUFree(t *testing.T) {
	a, err := parseStat(strings.NewReader("cpu  100 0 100 700 100 0 0 0 0 0\ncpu0 1 2 3 4\n"))
	if err != nil || a != (cpuTimes{total: 1000, idle: 800}) {
		t.Fatalf("parseStat = %+v, %v", a, err)
	}
	b, err := parseStat(strings.NewReader("cpu  400 0 200 1000 200 0 0 0 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	// 800 ticks went by, 400 of them idle: half of 4 cores is free.
	if got := cpuFree(a, b, 4); got != (resource.Amount{Total: 4000, Free: 2000}) {
		t.Errorf("cpuFree = %+v", got)
	}
	if got := cpuFree(b, b, 4); got.Free != 4000 {
		t.Errorf("no time passed: %+v, want all free", got)
	}
	if _, err := parseStat(strings.NewReader("intr 1 2\n")); !errors.Is(err, errFormat) {
		t.Errorf("no cpu line: %v", err)
	}
}

func TestParseNvidiaSMI(t *testing.T) {
	got, err := parseNvidiaSMI("0, NVIDIA A10G, 23028, 22500\n1, NVIDIA A10G, 23028, 100\n")
	if err != nil || len(got) != 2 || got[0].Name != "gpu0 NVIDIA A10G" ||
		got[1].Memory != (resource.Amount{Total: 23028 << 20, Free: 100 << 20}) {
		t.Errorf("parseNvidiaSMI = %+v, %v", got, err)
	}
	if got, err := parseNvidiaSMI(""); err != nil || got != nil {
		t.Errorf("no cards: %+v, %v", got, err)
	}
	for _, bad := range []string{"0, A10G, 10\n", "0, A10G, 10, 20\n", "0, A10G, [N/A], 1\n"} {
		if _, err := parseNvidiaSMI(bad); !errors.Is(err, errFormat) {
			t.Errorf("%q: %v, want errFormat", bad, err)
		}
	}
}

func TestMemoryAtLevel(t *testing.T) {
	for level, want := range map[uint32]uint64{0: 0, 40: 40 << 20, 100: 100 << 20, 130: 100 << 20} {
		if got := memoryAtLevel(100<<20, level); got.Total != 100<<20 || got.Free != want {
			t.Errorf("at level %d: %+v, want %d free", level, got, want)
		}
	}
}

func TestParseLoadAvg(t *testing.T) {
	raw := func(load uint32, scale uint64) []byte {
		b := binary.LittleEndian.AppendUint32(nil, load)
		return binary.LittleEndian.AppendUint64(append(b, make([]byte, 12)...), scale)
	}
	for load, want := range map[uint32]uint64{0: 8000, 2048: 7000, 2048 * 8: 0, 2048 * 20: 0} {
		if got, err := parseLoadAvg(raw(load, 2048), 8); err != nil || got.Total != 8000 || got.Free != want {
			t.Errorf("a load of %d in 2048: %+v, %v, want %d free", load, got, err, want)
		}
	}
	for name, b := range map[string][]byte{"short": make([]byte, 12), "no scale": raw(1, 0)} {
		if _, err := parseLoadAvg(b, 8); err == nil {
			t.Errorf("%s: read", name)
		}
	}
}
