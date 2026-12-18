// Command pin sets thread affinity before exec so every new worker inherits it.
// Used only by the isolated Linux benchmark, including the data services.
package main

import (
	"log"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"unsafe"
)

func main() {
	if len(os.Args) < 3 {
		log.Fatal("usage: pin MASK PROGRAM [ARG ...]")
	}
	mask, err := strconv.ParseUint(os.Args[1], 0, 64)
	if err != nil || mask == 0 {
		log.Fatal("invalid CPU mask")
	}
	runtime.LockOSThread()
	var want, actual [16]uint64
	want[0] = mask
	apply := func(op uintptr, bits *[16]uint64) {
		if _, _, errno := syscall.RawSyscall(op, 0, unsafe.Sizeof(*bits), uintptr(unsafe.Pointer(bits))); errno != 0 {
			log.Fatal(errno)
		}
	}
	apply(syscall.SYS_SCHED_SETAFFINITY, &want)
	apply(syscall.SYS_SCHED_GETAFFINITY, &actual)
	if actual != want {
		log.Fatalf("CPU mask requested %#x, received %#x", mask, actual[0])
	}
	log.Printf("verified CPU mask %#x for %s", mask, os.Args[2])
	log.Fatal(syscall.Exec(os.Args[2], os.Args[2:], os.Environ()))
}
