package nn

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

// Tensor is one tensor of a safetensors file; Data is a part of the file's bytes.
type Tensor struct {
	Dtype string
	Shape []int
	Data  []byte
}

var dtypeWidth = map[string]int{"F16": 2, "F32": 4, "I64": 8}

// ParseSafetensors reads the tensors of a .safetensors file: F16, F32 and I64.
func ParseSafetensors(raw []byte) (map[string]Tensor, error) {
	if len(raw) < 8 {
		return nil, fmt.Errorf("safetensors: %d bytes", len(raw))
	}
	n := binary.LittleEndian.Uint64(raw[:8])
	if n > uint64(len(raw)-8) {
		return nil, fmt.Errorf("safetensors: header of %d bytes in a %d-byte file", n, len(raw))
	}
	var head map[string]json.RawMessage
	if err := json.Unmarshal(raw[8:8+n], &head); err != nil {
		return nil, fmt.Errorf("safetensors header: %w", err)
	}
	data := raw[8+n:]
	out := make(map[string]Tensor, len(head))
	for name, msg := range head {
		if name == "__metadata__" {
			continue
		}
		var h struct {
			Dtype   string `json:"dtype"`
			Shape   []int  `json:"shape"`
			Offsets [2]int `json:"data_offsets"`
		}
		if err := json.Unmarshal(msg, &h); err != nil {
			return nil, fmt.Errorf("safetensors %s: %w", name, err)
		}
		size := dtypeWidth[h.Dtype]
		if size == 0 {
			return nil, fmt.Errorf("safetensors %s: dtype %s", name, h.Dtype)
		}
		for _, d := range h.Shape {
			if d < 0 || (d > 0 && size > len(data)/d) {
				return nil, fmt.Errorf("safetensors %s: data out of range", name)
			}
			size *= d
		}
		lo, hi := h.Offsets[0], h.Offsets[1]
		if lo < 0 || hi > len(data) || hi-lo != size {
			return nil, fmt.Errorf("safetensors %s: data out of range", name)
		}
		out[name] = Tensor{Dtype: h.Dtype, Shape: h.Shape, Data: data[lo:hi]}
	}
	return out, nil
}

// Floats is the tensor's F16 or F32 values.
func (t Tensor) Floats() []float32 {
	out := make([]float32, len(t.Data)/dtypeWidth[t.Dtype])
	t.CopyFloats(out, 0)
	return out
}

// CopyFloats fills dst with the F16 or F32 values from index at on.
func (t Tensor) CopyFloats(dst []float32, at int) {
	if t.Dtype == "F16" {
		b := t.Data[2*at : 2*(at+len(dst))]
		for i := range dst {
			dst[i] = halfToFloat(binary.LittleEndian.Uint16(b[2*i:]))
		}
		return
	}
	b := t.Data[4*at : 4*(at+len(dst))]
	for i := range dst {
		dst[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
}

// Ints is the tensor's I64 values.
func (t Tensor) Ints() []int64 {
	out := make([]int64, len(t.Data)/8)
	for i := range out {
		out[i] = int64(binary.LittleEndian.Uint64(t.Data[8*i:]))
	}
	return out
}

func halfToFloat(h uint16) float32 {
	sign := uint32(h>>15) << 31
	exp := uint32(h>>10) & 0x1f
	frac := uint32(h) & 0x3ff
	switch {
	case exp == 0x1f:
		return math.Float32frombits(sign | 0xff<<23 | frac<<13)
	case exp != 0:
		return math.Float32frombits(sign | (exp+112)<<23 | frac<<13)
	case frac == 0:
		return math.Float32frombits(sign)
	}
	e := uint32(113)
	for frac&0x400 == 0 {
		frac <<= 1
		e--
	}
	return math.Float32frombits(sign | e<<23 | (frac&0x3ff)<<13)
}
