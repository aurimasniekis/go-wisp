package assistant

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-x/hostexec"
)

// The limits of a brain container when ContainerLimits leaves them empty.
// The CPUs are fewer on a machine with fewer.
const (
	DefaultBrainMemory = "2g"
	DefaultBrainCPUs   = 2
	DefaultBrainPIDs   = 512
	// DefaultBrainTurns is how many turns run in a container at once.
	DefaultBrainTurns = 4
)

// minMemory is the smallest memory limit Docker takes.
const minMemory = 6 << 20

var (
	memorySize  = regexp.MustCompile(`^([0-9]+)([bkmgBKMG]?)$`)
	cpuCount    = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,3})?$`)
	networkName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
)

// ContainerLimits bounds the brain's containers (docs/brain.md, "Sandbox").
// An empty field takes its default; only Turns can be lifted.
type ContainerLimits struct {
	// Memory is the memory limit, swap included: bytes, or a number with
	// b, k, m or g, such as "512m".
	Memory string
	// CPUs is how many CPUs' time the container may use, such as "1.5".
	CPUs string
	// PIDs is how many processes and threads may run at once.
	PIDs string
	// Turns is how many brain turns may run in the container at once; the
	// others wait. "0" is no limit. The brain keeps to it, not Docker.
	Turns string
	// Network is the Docker network to join; empty is Docker's default.
	// The host's network and another container's are refused.
	Network string
}

// Check reports every invalid limit.
func (l ContainerLimits) Check() error {
	var errs []error
	if l.Memory != "" && !validMemory(l.Memory) {
		errs = append(errs, fmt.Errorf("brain memory limit %q: want at least 6m, as bytes or a number with b, k, m or g (such as 2g)", l.Memory))
	}
	if l.CPUs != "" {
		n, err := strconv.ParseFloat(l.CPUs, 64)
		if !cpuCount.MatchString(l.CPUs) || err != nil || n < 0.01 {
			errs = append(errs, fmt.Errorf("brain CPU limit %q: want a number of CPUs from 0.01, with at most 3 decimals (such as 1.5)", l.CPUs))
		}
	}
	if l.PIDs != "" {
		if n, err := strconv.Atoi(l.PIDs); err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("brain process limit %q: want a whole number above 0", l.PIDs))
		}
	}
	if l.Turns != "" {
		if n, err := strconv.Atoi(l.Turns); err != nil || n < 0 {
			errs = append(errs, fmt.Errorf("brain turn limit %q: want a whole number, 0 for no limit", l.Turns))
		}
	}
	switch {
	case l.Network == "":
	case strings.EqualFold(l.Network, "host"):
		errs = append(errs, fmt.Errorf("brain network %q: the host's network is refused", l.Network))
	case !networkName.MatchString(l.Network):
		errs = append(errs, fmt.Errorf("brain network %q: want the name of a Docker network", l.Network))
	}
	return errors.Join(errs...)
}

func validMemory(s string) bool {
	m := memorySize.FindStringSubmatch(s)
	if m == nil {
		return false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return false
	}
	shift := map[string]int{"k": 10, "m": 20, "g": 30}[strings.ToLower(m[2])]
	return n <= math.MaxInt64>>shift && n<<shift >= minMemory
}

// turns is Turns, or its default, as a number.
func (l ContainerLimits) turns() int {
	if n, err := strconv.Atoi(l.Turns); err == nil {
		return n
	}
	return DefaultBrainTurns
}

// startOptions are the options of a brain container's docker run: the
// limits, no capabilities and no new privileges.
func (l ContainerLimits) startOptions() []hostexec.StartOption {
	memory, cpus, pids := l.Memory, l.CPUs, l.PIDs
	if memory == "" {
		memory = DefaultBrainMemory
	}
	if cpus == "" {
		cpus = strconv.Itoa(min(DefaultBrainCPUs, runtime.NumCPU()))
	}
	if pids == "" {
		pids = strconv.Itoa(DefaultBrainPIDs)
	}
	opts := []hostexec.StartOption{hostexec.WithRunArgs(
		"--memory", memory, "--memory-swap", memory, // equal: no swap on top
		"--cpus", cpus,
		"--pids-limit", pids,
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
	)}
	if l.Network != "" {
		opts = append(opts, hostexec.WithNetwork(l.Network))
	}
	return opts
}

var limits struct {
	sync.Mutex
	set ContainerLimits
}

// SetContainerLimits bounds every brain container started after it. Call it
// once at start, before any brain starts; without it the defaults apply.
func SetContainerLimits(l ContainerLimits) error {
	if err := l.Check(); err != nil {
		return err
	}
	limits.Lock()
	defer limits.Unlock()
	limits.set = l
	return nil
}

func containerLimits() ContainerLimits {
	limits.Lock()
	defer limits.Unlock()
	return limits.set
}
