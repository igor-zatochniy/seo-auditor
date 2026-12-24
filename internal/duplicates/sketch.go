package duplicates

import (
	"encoding/base64"
	"encoding/binary"
	"hash/fnv"
)

const (
	// 512 значень дають похибку близько 1,5%: інакше серед тисяч пар схожих
	// товарів десятки випадково перейшли б поріг.
	sketchSize  = 512
	sketchRows  = 8
	sketchBands = 16
	// NearSimilarity — частка спільних фраз із п'яти слів, з якої тексти вважаємо
	// майже однаковими. Картки схожих товарів мають до 80–85% спільного опису.
	NearSimilarity = 90
)

// sketch — MinHash: частка однакових значень у двох сторінок наближено
// дорівнює частці їхніх спільних фраз, тому схожість можна показати у відсотках.
type sketch [sketchSize]byte

type sketchBuilder struct{ minimum [sketchSize]uint64 }

func newSketchBuilder() *sketchBuilder {
	b := &sketchBuilder{}
	for i := range b.minimum {
		b.minimum[i] = ^uint64(0)
	}
	return b
}

func mix64(v uint64) uint64 {
	v ^= v >> 30
	v *= 0xbf58476d1ce4e5b9
	v ^= v >> 27
	v *= 0x94d049bb133111eb
	return v ^ v>>31
}

var sketchSeeds = func() (seeds [sketchSize]uint64) {
	for i := range seeds {
		seeds[i] = mix64(uint64(i+1)*0x9e3779b97f4a7c15) | 1
	}
	return seeds
}()

func (b *sketchBuilder) add(phrase string) {
	h := fnv.New64a()
	_, _ = h.Write([]byte(phrase))
	base := mix64(h.Sum64())
	for i, seed := range sketchSeeds {
		// Множення на непарне число переставляє всі значення; зсув відкидає слабкі молодші біти.
		v := base * seed
		if v ^= v >> 32; v < b.minimum[i] {
			b.minimum[i] = v
		}
	}
}

func (b *sketchBuilder) encode() string {
	raw := make([]byte, sketchSize)
	for i, v := range b.minimum {
		raw[i] = byte(mix64(v))
	}
	return base64.RawStdEncoding.EncodeToString(raw)
}

func decodeSketch(value string) (*sketch, bool) {
	raw, err := base64.RawStdEncoding.DecodeString(value)
	if err != nil || len(raw) != sketchSize {
		return nil, false
	}
	s := sketch(raw)
	return &s, true
}

func (s *sketch) similarity(other *sketch) int {
	same := 0
	for i := range s {
		if s[i] == other[i] {
			same++
		}
	}
	return same * 100 / sketchSize
}

func (s *sketch) band(i int) uint64 {
	return binary.BigEndian.Uint64(s[i*sketchRows:])
}
