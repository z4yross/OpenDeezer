package deezer

import (
	"encoding/json"
	"testing"
)

func TestSyncedLinesTimesTheBreaks(t *testing.T) {
	var sync []syncLine
	raw := `[{"milliseconds":"1000","duration":"2000","line":"a"},{"line":""},{"milliseconds":"9000","duration":"1500","line":"b"},{"line":""},{"milliseconds":"20000","line":"c"}]`
	if err := json.Unmarshal([]byte(raw), &sync); err != nil {
		t.Fatal(err)
	}
	got := syncedLines(sync)
	want := []int64{1000, 3000, 9000, 10500, 20000}
	for i, w := range want {
		if got[i].TimeMS != w {
			t.Fatalf("line %d at %d, want %d (%+v)", i, got[i].TimeMS, w, got)
		}
	}
}

func TestSyncedLinesNeverGoBack(t *testing.T) {
	var sync []syncLine
	if err := json.Unmarshal([]byte(`[{"milliseconds":"5000","line":"a"},{"line":""},{"milliseconds":"4000","line":"b"}]`), &sync); err != nil {
		t.Fatal(err)
	}
	got := syncedLines(sync)
	if got[1].TimeMS != 5000 || got[2].TimeMS != 5000 {
		t.Fatalf("got %+v", got)
	}
}
