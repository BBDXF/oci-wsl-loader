package imgimport

import "testing"

func TestRawNeedAndCheckFree(t *testing.T) {
	j := `{"virtual-size": 10737418240, "actual-size": 1073741824}`
	if rawNeed(j, true) != 10737418240 || rawNeed(j, false) != 1073741824 || rawNeed("x", true) != 0 {
		t.Fatal("rawNeed")
	}
	fn := func(string) (uint64, uint64, error) { return 100 << 20, 50 << 20, nil }
	if err := CheckFree("/nonexistent/x", 60<<20, fn); err == nil {
		t.Fatal("want error")
	}
	if err := CheckFree("/nonexistent/x", 40<<20, fn); err != nil {
		t.Fatal(err)
	}
}
