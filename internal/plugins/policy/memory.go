package policy

import (
	"os"
	"runtime/metrics"
	"time"
)

// overCode is how a process that watchMemory ends does end.
const overCode = 4

// watchMemory ends this process once Go holds more than maxData bytes.
func watchMemory() {
	held := []metrics.Sample{{Name: "/memory/classes/total:bytes"}, {Name: "/memory/classes/heap/released:bytes"}}
	for {
		if metrics.Read(held); held[0].Value.Uint64()-held[1].Value.Uint64() > maxData {
			os.Exit(overCode)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
