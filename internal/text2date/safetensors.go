package text2date

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
)

type tensor struct {
	shape []int
	f32   []float32
	i64   []int64
}

func (t tensor) size() int {
	n := 1
	for _, d := range t.shape {
		n *= d
	}
	return n
}

// loadSafetensors is runtime.load_weights for a .safetensors file: F16 and F32 tensors as float32,
// I64 tensors as int64.
func loadSafetensors(raw []byte) (map[string]tensor, error) {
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
	out := make(map[string]tensor, len(head))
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
		t := tensor{shape: h.Shape}
		size := t.size()
		width := map[string]int{"F16": 2, "F32": 4, "I64": 8}[h.Dtype]
		if width == 0 {
			return nil, fmt.Errorf("safetensors %s: dtype %s", name, h.Dtype)
		}
		lo, hi := h.Offsets[0], h.Offsets[0]+size*width
		if lo < 0 || hi > len(data) {
			return nil, fmt.Errorf("safetensors %s: data out of range", name)
		}
		b := data[lo:hi]
		switch h.Dtype {
		case "F16":
			t.f32 = make([]float32, size)
			for i := range t.f32 {
				t.f32[i] = halfToFloat(binary.LittleEndian.Uint16(b[2*i:]))
			}
		case "F32":
			t.f32 = make([]float32, size)
			for i := range t.f32 {
				t.f32[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
			}
		case "I64":
			t.i64 = make([]int64, size)
			for i := range t.i64 {
				t.i64[i] = int64(binary.LittleEndian.Uint64(b[8*i:]))
			}
		}
		out[name] = t
	}
	return out, nil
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
