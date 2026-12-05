//go:build windows

package extractor

import (
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var pdfWorkerJob windows.Handle

func constrainPDFWorker() error {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("create job: %w", err)
	}

	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY | windows.JOB_OBJECT_LIMIT_PROCESS_TIME
	limits.BasicLimitInformation.PerProcessUserTimeLimit = int64(pdfWorkerCPUSeconds) * int64(time.Second/(100*time.Nanosecond))
	limits.ProcessMemoryLimit = uintptr(pdfWorkerMemoryBytes)
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return fmt.Errorf("set job limits: %w", err)
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		_ = windows.CloseHandle(job)
		return fmt.Errorf("assign job: %w", err)
	}
	pdfWorkerJob = job // keep the limiting job alive for the worker's lifetime
	return nil
}
