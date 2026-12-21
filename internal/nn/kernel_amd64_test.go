package nn

import (
	"testing"

	"golang.org/x/sys/cpu"
)

func TestKernelAVX2(t *testing.T) {
	if !cpu.X86.HasAVX2 || !cpu.X86.HasFMA {
		t.Skip("no AVX2 and FMA")
	}
	checkKernel(t, kernelAVX2, 6)
}

func TestKernelAVX512(t *testing.T) {
	if !cpu.X86.HasAVX512F {
		t.Skip("no AVX-512")
	}
	checkKernel(t, kernelAVX512, 12)
}
