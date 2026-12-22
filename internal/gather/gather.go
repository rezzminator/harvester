// Package gather exposes only the process liveness the prunes need: which
// executables live processes run from.
//
// Entry points:
//   - LiveExecutables: pid to executable path for every readable process, Linux and macOS.
//   - RunningFrom: the pid of a process whose executable lies under a directory.
//   - NewProcFS: the process table (PIDs, Executable, ProcessIdentity) behind them.
//
// Files:
//   - live.go: LiveExecutables and RunningFrom, the one door the environment and binary prunes call.
//   - procfs.go: the process-table interfaces and the /proc reader.
//   - procfs_darwin.go, procfs_native_darwin.go: the macOS table.
//   - procfs_native_linux.go: the native Linux table.
package gather
