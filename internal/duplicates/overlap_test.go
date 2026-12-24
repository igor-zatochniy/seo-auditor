package duplicates

import "testing"

func TestOverlapIgnoresOrderAndCountsRepeats(t *testing.T) {
	text := func(blocks ...string) *PageText {
		p := &PageText{}
		for _, block := range blocks {
			p.Write([]byte(block), 1)
			p.Boundary()
		}
		return p
	}
	for _, test := range []struct {
		a, b          *PageText
		common, total int
	}{
		{text("Чай зелений", "Ціна 100"), text("ціна: 100 чай", "ЗЕЛЕНИЙ!"), 4, 4},
		{text("чай чай чай"), text("чай"), 1, 3},
		{text("чай"), text(), 0, 1},
		{nil, text("чай"), 0, 0},
	} {
		if common, total := Overlap(test.a, test.b); common != test.common || total != test.total {
			t.Errorf("спільних %d із %d, очікується %d із %d", common, total, test.common, test.total)
		}
	}
	if _, ok := Similarity("", "x"); ok {
		t.Error("без підписів схожість невідома")
	}
}
