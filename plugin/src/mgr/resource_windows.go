//go:build windows

package mgr

import (
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

// PE 资源段读取（PLUGIN-ASSET-1 resource 模式）：原生 exe 可把 webui 以 `.syso`
// 打进 `RT_RCDATA`，宿主按数据文件加载后取出，不经桥、不落盘。
var (
	kernel32           = syscall.NewLazyDLL("kernel32.dll")
	procLoadLibraryExW = kernel32.NewProc("LoadLibraryExW")
	procFindResourceW  = kernel32.NewProc("FindResourceW")
	procSizeofResource = kernel32.NewProc("SizeofResource")
	procLoadResource   = kernel32.NewProc("LoadResource")
	procLockResource   = kernel32.NewProc("LockResource")
	procFreeLibrary    = kernel32.NewProc("FreeLibrary")
	procRtlMoveMemory  = kernel32.NewProc("RtlMoveMemory")
)

const (
	loadLibraryAsDatafile = 0x00000002
	rtRCDATA              = 10
)

// loadExeResource 读取 exe 的 PE `RT_RCDATA` 资源（name 可为数字 id 或字符串名）。
// 只以数据文件方式加载（不执行）；exe / 资源缺失 → found=false。
func loadExeResource(exe, name string) ([]byte, bool, error) {
	if exe == "" || name == "" {
		return nil, false, nil
	}
	exePtr, err := syscall.UTF16PtrFromString(exe)
	if err != nil {
		return nil, false, err
	}
	h, _, callErr := procLoadLibraryExW.Call(uintptr(unsafe.Pointer(exePtr)), 0, loadLibraryAsDatafile)
	if h == 0 {
		return nil, false, callErr
	}
	defer procFreeLibrary.Call(h)

	var namePtr uintptr
	if n, convErr := strconv.Atoi(name); convErr == nil {
		namePtr = uintptr(n)
	} else {
		np, ptrErr := syscall.UTF16PtrFromString(name)
		if ptrErr != nil {
			return nil, false, ptrErr
		}
		namePtr = uintptr(unsafe.Pointer(np))
	}
	res, _, _ := procFindResourceW.Call(h, namePtr, rtRCDATA)
	if res == 0 {
		return nil, false, nil
	}
	size, _, _ := procSizeofResource.Call(h, res)
	if size == 0 {
		return []byte{}, true, nil
	}
	data, _, _ := procLockResource.Call(res)
	if data == 0 {
		return nil, false, nil
	}
	return bytesAt(data, int(size)), true, nil
}

// bytesAt 把 Win32 资源内存拷贝到 Go 切片（走 RtlMoveMemory，避免 uintptr→Pointer 转换）。
func bytesAt(p uintptr, n int) []byte {
	if p == 0 || n <= 0 {
		return nil
	}
	out := make([]byte, n)
	procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&out[0])), p, uintptr(n))
	runtime.KeepAlive(out)
	return out
}
