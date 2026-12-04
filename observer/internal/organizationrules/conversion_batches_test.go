package organizationrules

import (
	"testing"
)

func TestConversionUnitsKeepEveryCharacterAndStableOffsets(t *testing.T) {
	source := "# Policy\n\n- Use stable service.name on traces; use unique service.instance.id per replica. Keep host identity separate.\n| name | unit |\n| request.duration | s |\nUse version 1.2 and https://example.invalid/path.\n"
	units := conversionUnits(source)
	if len(units) != 3 {
		t.Fatalf("units=%d: %+v", len(units), units)
	}
	for _, u := range units {
		if source[u.Start:u.End] != u.Text {
			t.Fatalf("invalid offsets %+v", u)
		}
	}
	covered := make([]bool, len(source))
	for _, u := range units {
		for i := u.Start; i < u.End; i++ {
			covered[i] = true
		}
	}
	for i, c := range []byte(source) {
		if !covered[i] && c != ' ' && c != '\n' && c != '\t' && c != '\r' {
			t.Fatalf("omitted byte %d", i)
		}
	}
	after := conversionUnits("Unrelated introduction\n\n" + source)
	for i, u := range units {
		if u.ID != after[i+1].ID {
			t.Fatal("unrelated insertion changed source IDs")
		}
	}
}
