package main

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func bindComfyJob(job windows.Handle, pid uint32) error {
	return bindOwnedJob(job, pid)
}

func bindOwnedJob(job windows.Handle, pid uint32) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return err
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(h)
	return windows.AssignProcessToJobObject(job, h)
}

var tcpTable = windows.NewLazySystemDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

// Check the accepted connection, not just the listening port, before sending
// any prompt or /free. A competing process can win the ephemeral bind race.
func comfyConnection(pid uint32, port, peer int) bool {
	return pid != 0 && loopbackOwner(port, peer) == pid
}
func loopbackOwner(port, peer int) uint32 {
	var size uint32 = 16 << 10
	for attempt := 0; attempt < 3 && size <= 8<<20; attempt++ {
		buf := make([]byte, size)
		code, _, _ := tcpTable.Call(pointer(&buf[0]), pointer(&size), 0, windows.AF_INET, 5, 0)
		if code == uintptr(windows.ERROR_INSUFFICIENT_BUFFER) {
			continue
		}
		if code != 0 || len(buf) < 4 {
			return 0
		}
		count := binary.LittleEndian.Uint32(buf)
		buf = buf[4:]
		for ; count > 0 && len(buf) >= 24; count-- {
			if binary.LittleEndian.Uint32(buf[4:]) == 0x0100007f && int(binary.BigEndian.Uint16(buf[8:])) == port &&
				int(binary.BigEndian.Uint16(buf[16:])) == peer && binary.LittleEndian.Uint32(buf[12:]) == 0x0100007f && binary.LittleEndian.Uint32(buf) == 5 {
				return binary.LittleEndian.Uint32(buf[20:])
			}
			buf = buf[24:]
		}
		break
	}
	return 0
}

func ownedTransport(pid uint32, port int) *http.Transport {
	return &http.Transport{DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp4", addr)
		if err != nil {
			return nil, err
		}
		if !comfyConnection(pid, port, c.LocalAddr().(*net.TCPAddr).Port) {
			c.Close()
			return nil, errors.New("无法确认 ComfyUI 连接归属")
		}
		return c, nil
	}}
}
