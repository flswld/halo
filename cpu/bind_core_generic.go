//go:build !cgo && !linux && !windows

package cpu

// BindCpuCore 在缺少绑核实现的平台返回 false
func BindCpuCore(core int) bool {
	return false
}

// UnbindCpuCore 在缺少绑核实现的平台返回 false
func UnbindCpuCore() bool {
	return false
}
