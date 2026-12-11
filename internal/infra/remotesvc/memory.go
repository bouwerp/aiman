package remotesvc

// The memory engine's unit runs `aiman memory engine run`, a foreground
// `docker compose up` of the Hindsight project. Its containers run under
// docker.service, not in this unit's cgroup, so the unit's MemoryMax and
// CPUQuota bound only the compose client; the compose file's mem_limit and
// cpus values bound the engine. TimeoutStopSec leaves compose time to stop
// the worker, whose own grace period is 75s.
const (
	memoryUnit        = "aiman-memory"
	memoryExecLine    = "%h/.local/bin/aiman memory engine run"
	memoryLogFile     = "$HOME/.aiman/memory.log"
	memoryPidFile     = "$HOME/.aiman/memory.pid"
	memoryProcPattern = "[a]iman memory engine run"
	memoryLimits      = "MemoryMax=3G\nCPUQuota=200%\nTimeoutStopSec=100\n"
)
