package worker

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// oomExtra is how much likelier than wisp itself the kernel is to kill a
// worker when memory runs out: as if it used half of all memory more.
const oomExtra = 500

// killFirst raises the OOM score of process pid above wisp's own. What the
// process starts later inherits it: with the terminals' core, every worker.
// Raising needs no privilege; where it can't be done (not Linux) nothing
// changes.
func killFirst(pid int) {
	b, err := os.ReadFile("/proc/self/oom_score_adj")
	if err != nil || pid <= 0 {
		return
	}
	own, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return
	}
	_ = os.WriteFile(fmt.Sprintf("/proc/%d/oom_score_adj", pid), []byte(strconv.Itoa(min(own+oomExtra, 1000))), 0)
}
