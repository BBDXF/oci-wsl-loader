package tui

import "testing"

// TestPullSourceColumnsAlign: rows with and without a mirror choice share one
// column layout, so the URL column starts at the same cell on every row.
func TestPullSourceColumnsAlign(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('2'))
	m.sources = []SourceInfo{
		{Name: "lxc-images", Type: "simplestreams", URL: "https://a.example", MirrorIDs: []string{"official", "auto"}, Mirror: "auto"},
		{Name: "docker-hub", Type: "oci", URL: "https://b.example"},
		{Name: "世界", Type: "oci", URL: "https://c.example"},
	}
	col := -1
	for _, l := range m.View().Lines() {
		for _, u := range []string{"https://a.example", "https://b.example", "https://c.example"} {
			if i := indexCell(l, u); i >= 0 {
				if col >= 0 && i != col {
					t.Fatalf("URL column differs (%d vs %d): %q", i, col, l)
				}
				col = i
			}
		}
	}
	if col < 0 {
		t.Fatal("no source rows")
	}
}

func indexCell(l, sub string) int {
	for i := range l {
		if len(l[i:]) >= len(sub) && l[i:i+len(sub)] == sub {
			return strWidth(l[:i])
		}
	}
	return -1
}
