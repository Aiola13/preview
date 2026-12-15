package daemon

import (
	"testing"
	"time"
)

func TestCPUMeter(t *testing.T) {
	var m cpuMeter
	t0 := time.Unix(1000, 0)
	if p := m.percent("u", 0, t0); p != -1 {
		t.Fatalf("premier relevé : %v", p)
	}
	// 2 cœurs pleins pendant 10 s.
	if p := m.percent("u", 20e9, t0.Add(10*time.Second)); p < 199 || p > 201 {
		t.Fatalf("2 cœurs : %v", p)
	}
	// Relevé trop proche : mesuré depuis le précédent, sans le remplacer.
	if p := m.percent("u", 20.5e9, t0.Add(11*time.Second)); p < 49 || p > 51 {
		t.Fatalf("relevé proche : %v", p)
	}
	// Unité relancée : compteur revenu à zéro.
	if p := m.percent("u", 1e9, t0.Add(20*time.Second)); p != -1 {
		t.Fatalf("compteur remis à zéro : %v", p)
	}
}
