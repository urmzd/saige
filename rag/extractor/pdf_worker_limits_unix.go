//go:build linux || darwin

package extractor

import (
	"fmt"
	"syscall"
)

func constrainPDFWorker() error {
	if err := setPDFWorkerLimit(syscall.RLIMIT_AS, pdfWorkerMemoryBytes, pdfWorkerMemoryBytes); err != nil {
		return fmt.Errorf("address space: %w", err)
	}
	if err := setPDFWorkerLimit(syscall.RLIMIT_CPU, pdfWorkerCPUSeconds, pdfWorkerCPUSeconds+1); err != nil {
		return fmt.Errorf("cpu: %w", err)
	}
	return nil
}

func setPDFWorkerLimit(resource int, soft, hard uint64) error {
	var current syscall.Rlimit
	if err := syscall.Getrlimit(resource, &current); err != nil {
		return err
	}
	if current.Max < hard {
		hard = current.Max
	}
	if current.Cur < soft {
		soft = current.Cur
	}
	if soft > hard {
		soft = hard
	}
	return syscall.Setrlimit(resource, &syscall.Rlimit{Cur: soft, Max: hard})
}
