//go:build !windows

package mgr

// loadExeResource 在非 Windows 平台不可用（PE 资源段是 Windows 专有形态）。
func loadExeResource(exe, name string) ([]byte, bool, error) {
	return nil, false, nil
}
