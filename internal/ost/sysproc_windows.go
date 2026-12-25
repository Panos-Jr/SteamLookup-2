
 //go:build windows

package ost

import (
	"errors"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	th32csSnapProcess = 0x00000002
	invalidHandle     = ^uintptr(0)

	createNoWindow  = 0x08000000
	detachedProcess = 0x00000008
)

var (
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procCreateToolhelpSnapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32First         = kernel32.NewProc("Process32FirstW")
	procProcess32Next          = kernel32.NewProc("Process32NextW")
	procCloseHandle            = kernel32.NewProc("CloseHandle")
)

type processEntry32W struct {
	dwSize              uint32
	cntUsage            uint32
	th32ProcessID       uint32
	th32DefaultHeapID   uintptr
	th32ModuleID        uint32
	cntThreads          uint32
	th32ParentProcessID uint32
	pcPriClassBase      int32
	dwFlags             uint32
	szExeFile           [260]uint16
}

func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: detachedProcess,
	}
}

func noWindow(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: createNoWindow,
	}
}

func listProcessNames() ([]string, error) {
	snapshot, _, callErr := procCreateToolhelpSnapshot.Call(
		uintptr(th32csSnapProcess),
		0,
	)

	if snapshot == invalidHandle {
		if callErr != syscall.Errno(0) {
			return nil, callErr
		}
		return nil, errors.New("CreateToolhelp32Snapshot failed")
	}

	defer procCloseHandle.Call(snapshot)

	var entry processEntry32W
	entry.dwSize = uint32(unsafe.Sizeof(entry))

	ok, _, callErr := procProcess32First.Call(
		snapshot,
		uintptr(unsafe.Pointer(&entry)),
	)

	if ok == 0 {
		if callErr != syscall.Errno(0) {
			return nil, callErr
		}
		return nil, errors.New("Process32FirstW failed")
	}

	var names []string

	for {
		name := syscall.UTF16ToString(entry.szExeFile[:])
		if name != "" {
			names = append(names, name)
		}

		entry.dwSize = uint32(unsafe.Sizeof(entry))

		ok, _, _ = procProcess32Next.Call(
			snapshot,
			uintptr(unsafe.Pointer(&entry)),
		)

		if ok == 0 {
			break
		}
	}

	return names, nil
}

func killSteamProcess() error {
	cmd := exec.Command("taskkill", "/F", "/IM", "steam.exe")
	noWindow(cmd)

	// Verify the process state rather than relying on taskkill's exit code.
	_ = cmd.Run()

	deadline := time.Now().Add(5 * time.Second)

	for time.Now().Before(deadline) {
		names, err := listProcessNames()
		if err != nil {
			return err
		}

		running := false

		for _, name := range names {
			if strings.EqualFold(name, "steam.exe") {
				running = true
				break
			}
		}

		if !running {
			return nil
		}

		time.Sleep(100 * time.Millisecond)
	}

	return errors.New("Steam is still running after the termination timeout")
}
