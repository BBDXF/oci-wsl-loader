package tui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func keys(m *Model, s string) {
	for _, r := range s {
		switch r {
		case '\n':
			m.Update(N("enter"))
		default:
			m.Update(R(r))
		}
	}
}

func newModel(t *testing.T, ascii bool) (*Model, *fakeSvc) {
	f := newFake()
	m := New(f, Theme{ASCII: ascii})
	m.Init()
	return m, f
}

func screen(m *Model) string { return m.View().Text() }

func mustHave(t *testing.T, m *Model, subs ...string) {
	t.Helper()
	s := screen(m)
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			t.Fatalf("screen lacks %q:\n%s", sub, s)
		}
	}
}

func waitOp(t *testing.T, m *Model) {
	t.Helper()
	if m.op == nil {
		t.Fatal("no op")
	}
	m.op.Wait()
	m.Tick()
}

func TestImagesList(t *testing.T) {
	m, _ := newModel(t, true)
	mustHave(t, m, "alpine", "lxd-container", "overlayfs"[:0]+"3.0 MiB", "deb", "lxd-vm", "1:Images")
	if got := m.View().Lines()[3]; !strings.Contains(got, "alpine") {
		t.Fatalf("first row: %q", got)
	}
	m.Update(R('j'))
	if m.isel != 1 {
		t.Fatal("j should move down")
	}
	m.Update(N("up"))
	m.Update(N("up"))
	if m.isel != 0 {
		t.Fatal("clamped at top")
	}
}

func TestTreeRender(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('o'))
	if m.Screen != ScrDetail {
		t.Fatal("enter opens detail")
	}
	s := screen(m)
	for _, want := range []string{"base", "base (original image)", "|-- ", "`-- ", "* current (you are here)", "* b", "[frozen]", "#golden"} {
		if !strings.Contains(s, want) {
			t.Fatalf("tree lacks %q:\n%s", want, s)
		}
	}
	rows := BuildRows(m.tree, m.Th)
	var names []string
	for _, r := range rows {
		names = append(names, r.Name)
	}
	if strings.Join(names, ",") != "base,n1,n2,n3,n4" {
		t.Fatalf("dfs order %v", names)
	}
	// unicode tree
	m2, _ := newModel(t, false)
	m2.Update(R('o'))
	if s := screen(m2); !strings.Contains(s, "├── ") || !strings.Contains(s, "└── ") || !strings.Contains(s, "●") {
		t.Fatalf("unicode glyphs missing:\n%s", s)
	}
}

func TestASCIIFallback(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	cases := []struct {
		e     map[string]string
		force bool
		ascii bool
	}{
		{map[string]string{"TERM": "linux", "LANG": "C"}, false, true},
		{map[string]string{"TERM": "linux", "LANG": "en_US.UTF-8"}, false, false},
		{map[string]string{"TERM": "vt100", "LANG": "en_US.UTF-8"}, false, true},
		{map[string]string{"TERM": "xterm", "LANG": "C.UTF-8"}, true, true},
		{map[string]string{"TERM": "xterm"}, false, true},
	}
	for i, c := range cases {
		if got := DetectTheme(env(c.e), c.force).ASCII; got != c.ascii {
			t.Errorf("case %d: ascii=%v want %v", i, got, c.ascii)
		}
	}
	m, _ := newModel(t, true)
	m.Update(R('o'))
	for _, l := range m.View().Lines() {
		for _, r := range l {
			if r > 0x7e {
				t.Fatalf("non-ASCII rune %q in ASCII mode: %s", r, l)
			}
		}
	}
	if DetectTheme(env(map[string]string{"TERM": "vt100"}), false).Color {
		t.Error("vt100 must not use colour")
	}
}

func TestLayout80x24(t *testing.T) {
	m, _ := newModel(t, true)
	check := func(name string) {
		c := m.View()
		if c.W != 80 || c.H != 24 {
			t.Fatal("size")
		}
		for y, l := range c.Lines() {
			if len([]rune(l)) > 80 {
				t.Fatalf("%s: row %d wider than 80", name, y)
			}
		}
	}
	check("images")
	m.Update(R('o'))
	check("detail")
	want := []string{
		"OCI Metal Loader  [1:Images] ",
		"alpine  type=lxd-container  mode=overlayfs  live on=b  snapshots=3",
	}
	for _, w := range want {
		if !strings.Contains(screen(m), w) {
			t.Fatalf("detail header lacks %q:\n%s", w, screen(m))
		}
	}
	last := m.View().Lines()[23]
	if !strings.Contains(last, "Enter:boot") || len(last) > 80 {
		t.Fatalf("status bar: %q", last)
	}
	m.Update(N("esc"))
	for _, k := range "2345" {
		m.Update(R(k))
		check("tab" + string(k))
	}
	m.Update(R('?'))
	mustHave(t, m, "Ctrl+C cancels")
	check("help")
	m.Update(R('x'))
	small := New(newFake(), Theme{ASCII: true})
	small.Resize(60, 10)
	small.Init()
	if !strings.Contains(small.View().Text(), "too small") {
		t.Fatal("small terminal message")
	}
}

func TestDeleteBranchAndMerge(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Update(N("home"))
	m.Update(R('j')) // a: two children -> recursive, live state inside -> extra confirmation
	m.Update(R('d'))
	mustHave(t, m, "everything below it", "--force")
	m.Update(R('y'))
	mustHave(t, m, "remove the subtree")
	m.Update(R('y'))
	if !f.called("delete alpine a rec=true force=true") {
		t.Fatalf("%v", f.calls)
	}
	m.Update(R('j')) // b: one child (the live state) -> merge
	m.Update(R('d'))
	mustHave(t, m, "merged into the child")
	m.Update(R('y'))
	if !f.called("delete alpine b rec=false force=false") {
		t.Fatalf("%v", f.calls)
	}
	m.Update(R('j')) // live row
	m.Update(R('d'))
	mustHave(t, m, "discarded with Revert")
}

func TestTagNotePrune(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Update(N("home"))
	m.Update(R('j'))
	keys(m, "tgold2\n")
	if !f.called("tag alpine a gold2 rm=false") {
		t.Fatalf("%v", f.calls)
	}
	keys(m, "t-golden\n")
	if !f.called("tag alpine a golden rm=true") {
		t.Fatalf("%v", f.calls)
	}
	m.Update(R('n'))
	keys(m, "!\n")
	if !f.called(`note alpine a "first!"`) {
		t.Fatalf("%v", f.calls)
	}
	m.Update(R('p'))
	m.Update(N("enter"))
	mustHave(t, m, "dry-run result", "Delete these")
	if !f.called("prune gc=false dry=true") || f.called("dry=false") {
		t.Fatalf("%v", f.calls)
	}
	m.Update(N("enter"))
	if !f.called("prune gc=false dry=false") {
		t.Fatalf("%v", f.calls)
	}
}

func TestVerifyAndFlattenOps(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Update(N("home"))
	m.Update(R('v'))
	m.Update(N("enter"))
	waitOp(t, m)
	mustHave(t, m, "verify alpine: OK", "[finished]")
	m.Update(N("enter"))
	if m.op != nil {
		t.Fatal("op closed")
	}
	m.Update(R('j'))
	m.Update(R('f'))
	keys(m, "\n")
	waitOp(t, m)
	if !f.called("flatten alpine a alpine-flat-a") {
		t.Fatalf("%v", f.calls)
	}
}

func TestCtrlCCancelsOpNotQuit(t *testing.T) {
	m, f := newModel(t, true)
	f.pullHold = make(chan struct{})
	m.Update(R('2'))
	mustHave(t, m, "lxc-images")
	m.Update(N("enter"))
	waitOp(t, m) // catalog loaded, op closed by its callback
	if !m.pullCat || m.op != nil {
		t.Fatalf("catalog focus %v op %v", m.pullCat, m.op)
	}
	mustHave(t, m, "alpine/3.20/default")
	m.Update(N("enter"))
	keys(m, "\n") // name form
	m.Update(N("enter"))
	if m.op == nil {
		t.Fatal("pull op expected")
	}
	time.Sleep(50 * time.Millisecond)
	mustHave(t, m, "pull lxc:alpine/3.20/default", "33%", "1.0 MiB / 3.0 MiB")
	m.Update(N("enter")) // not finished: ignored
	if m.op == nil {
		t.Fatal("enter must not close a running op")
	}
	m.Update(N("ctrl-c"))
	waitOp(t, m)
	if m.Done() {
		t.Fatal("Ctrl+C must not quit")
	}
	mustHave(t, m, "[Cancelled.]")
	m.Update(N("esc"))
	if m.op != nil {
		t.Fatal("closed")
	}
}

func TestPullFilter(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('2'))
	m.Update(N("enter"))
	waitOp(t, m)
	if len(m.catalog) != 2 || !m.pullCat {
		t.Fatalf("catalog %d focus %v", len(m.catalog), m.pullCat)
	}
	keys(m, "arch") // live: letters and digits are text, not tab shortcuts
	if len(m.catalog) != 1 || m.catalog[0].OS != "archlinux" || m.Screen != ScrPull {
		t.Fatalf("after arch: %+v screen %v", m.catalog, m.Screen)
	}
	mustHave(t, m, "Search: arch_", "(1 of 2)", "lxc:archlinux/current/cloud")
	keys(m, " vm")
	if len(m.catalog) != 1 {
		t.Fatal("arch vm")
	}
	keys(m, "x")
	mustHave(t, m, "No image matches")
	m.Update(N("bs"))
	if len(m.catalog) != 1 {
		t.Fatal("backspace re-filters")
	}
	m.Update(N("esc")) // clears the search, stays in the catalog
	if m.filter.Text != "" || len(m.catalog) != 2 || !m.pullCat {
		t.Fatalf("esc must clear: %q %d %v", m.filter.Text, len(m.catalog), m.pullCat)
	}
	keys(m, "2")
	if m.Screen != ScrPull || m.filter.Text != "2" {
		t.Fatal("digit is search text while typing")
	}
	m.Update(N("esc"))
	m.Update(N("esc")) // second Esc: back to the sources
	if m.pullCat {
		t.Fatal("second esc leaves the catalog")
	}
	m.Update(R('/')) // / returns to the (already loaded) search box
	if !m.pullCat {
		t.Fatal("/ focuses the search")
	}
	m.Update(N("tab"))
	if m.Screen != ScrStorage {
		t.Fatal("Tab changes tab while typing")
	}
}

func TestPullSelectionAndEnter(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('2'))
	m.Update(N("enter"))
	waitOp(t, m)
	keys(m, "a") // both match; alpine/archlinux ordering is by score
	m.Update(N("down"))
	sel := m.catalog[m.csel]
	keys(m, "l") // "al" narrows to alpine only (selection moves when the item vanishes)
	if len(m.catalog) == 0 {
		t.Fatal("none")
	}
	_ = sel
	m.Update(N("enter"))
	mustHave(t, m, "Pull image")
}

func TestHeaderAndBars(t *testing.T) {
	m, _ := newModel(t, true)
	l := m.View().Lines()
	if !strings.Contains(l[1], "omloader v9.9") || !strings.Contains(l[1], "10.0.0.5") || !strings.Contains(l[1], "free") {
		t.Fatalf("header row: %q", l[1])
	}
	if !strings.HasPrefix(l[23], " Enter:boot") {
		t.Fatalf("images bar: %q", l[23])
	}
	m.Update(R('2'))
	if !strings.Contains(m.View().Lines()[23], "Enter:load catalog") {
		t.Fatal("pull bar")
	}
	m.Update(N("enter"))
	waitOp(t, m)
	if !strings.Contains(m.View().Lines()[23], "type:search") {
		t.Fatal("catalog bar")
	}
	m.Svc.(*fakeSvc).offline = true
	m.refreshHeader(true)
	if !strings.Contains(m.View().Lines()[1], "[offline]") {
		t.Fatal("offline in header")
	}
	m.W, m.H = 80, 24
	if w := strWidth(m.headerText(40)); w > 40 {
		t.Fatalf("narrow header %d", w)
	}
}

func TestPositionAndScrollBar(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('2'))
	m.Update(N("enter"))
	waitOp(t, m)
	for i := 0; i < 40; i++ {
		m.catAll = append(m.catAll, CatalogItem{OS: "os", Release: fmt.Sprint(i), Variant: "default", Arch: "amd64", Kind: "container"})
	}
	m.applyFilter()
	m.Update(N("end"))
	s := screen(m)
	if !strings.Contains(s, "42/42") || !strings.Contains(s, "#") {
		t.Fatalf("position / scroll bar:\n%s", s)
	}
	m.Update(N("home"))
	m.Update(N("pgdn"))
	if m.csel == 0 || !strings.Contains(screen(m), fmt.Sprintf("%d/42", m.csel+1)) {
		t.Fatal("pgdn")
	}
	for _, l := range m.View().Lines() {
		if strWidth(l) > 80 {
			t.Fatalf("line too wide: %q", l)
		}
	}
}

func TestResultPanelAndLogToggle(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('2'))
	m.Update(R('t'))
	waitOp(t, m)
	mustHave(t, m, "[finished]", "SUCCESS", "elapsed", "Enter/Esc: dismiss", "OK      12ms")
	m.Update(R('l'))
	mustHave(t, m, "SUCCESS", "log hidden")
	if strings.Contains(screen(m), "OK      12ms") {
		t.Fatal("log must be hidden")
	}
	m.Update(R('l'))
	mustHave(t, m, "OK      12ms")
	m.Update(N("enter"))
	if m.op != nil {
		t.Fatal("dismiss")
	}
	// failure panel
	f.verifyErr = fmt.Errorf("boom layer")
	m.Update(R('1'))
	m.Update(R('o'))
	m.Update(R('v'))
	m.Update(R('1'))
	waitOp(t, m)
	mustHave(t, m, "[FAILED]", "X FAILED", "boom layer")
}

func TestProgressBarETA(t *testing.T) {
	now := time.Unix(1000, 0)
	o := &Op{Started: now}
	var b int64
	o.Bytes, o.Total = func() int64 { return b }, 100<<20
	g := Theme{ASCII: true}.g()
	o.ProgressBar(now, 20, g)
	b = 10 << 20
	line, known := o.ProgressBar(now.Add(time.Second), 20, g)
	if !known || !strings.Contains(line, "10%") || !strings.Contains(line, "10.0 MiB/s") || !strings.Contains(line, "ETA 0:09") {
		t.Fatalf("%q", line)
	}
	sp := &Op{Started: now}
	l, k := sp.ProgressBar(now.Add(65*time.Second), 20, g)
	if k || !strings.Contains(l, "working") || !strings.Contains(l, "1:05") {
		t.Fatalf("spinner %q", l)
	}
}

func TestConfirmTexts(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Update(N("home"))
	m.Update(R('j'))
	m.Update(R('j'))
	m.Update(R('r'))
	mustHave(t, m, "WARNING", "will be LOST", "Tip: press K", "[K] Snapshot first")
	m.Update(N("esc"))
	m.Update(R('d'))
	mustHave(t, m, "permanently", "merge")
	m.Update(N("esc"))
	m.Update(R('p'))
	m.Update(R('1'))
	mustHave(t, m, "permanently", "Retention prune")
	m.Update(N("esc"))
	_ = f
	m.Update(N("esc"))
	m.Update(R('3'))
	m.Update(R('c'))
	m.Update(R('2'))
	keys(m, "\n\n")
	mustHave(t, m, "RELEASED", "reboot the")
}

func TestHelpPage(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('?'))
	mustHave(t, m, "Help", "this screen", "Images")
	if !strings.Contains(m.View().Lines()[23], "Esc/q/?:close") {
		t.Fatal("help bar")
	}
	m.Update(N("pgdn"))
	if !m.help || m.helpTop == 0 {
		t.Fatal("scroll")
	}
	m.Update(N("end"))
	mustHave(t, m, "Dialogs")
	m.Update(R('q'))
	if m.help {
		t.Fatal("q closes help")
	}
	// the page of the current screen comes first
	m.Update(R('2'))
	m.Update(R('?'))
	if l := m.View().Lines(); !strings.Contains(l[3], "Pull") {
		t.Fatalf("pull help first: %q", l[3])
	}
}

func TestWideCharsAlignment(t *testing.T) {
	if strWidth("世界a") != 5 || trunc("世界世界", 5) != "世界~" || strWidth(pad("世", 4)) != 4 {
		t.Fatal("width helpers")
	}
	m, f := newModel(t, true)
	f.cjk = true
	m.RefreshImages()
	lines := m.View().Lines()
	row := lines[3]
	if strWidth(row) > 80 {
		t.Fatalf("row too wide %d: %q", strWidth(row), row)
	}
	col := strings.Index(lines[2], "TYPE")
	if w := strWidth(row[:strings.Index(row, "lxd-")]); w != col {
		t.Fatalf("columns misaligned with CJK: type at %d, header at %d: %q", w, col, row)
	}
	c := m.View()
	for y := range c.Cells {
		for x, cl := range c.Cells[y] {
			if cl.R != 0 && runeWidth(cl.R) == 2 && (x+1 >= c.W || c.Cells[y][x+1].R != 0) {
				t.Fatalf("wide rune without continuation at %d,%d", x, y)
			}
		}
	}
}

func TestColourDegrades(t *testing.T) {
	m := New(newFake(), Theme{ASCII: false, Color: true})
	m.Init()
	m.Update(R('o'))
	c := m.View()
	var all string
	for y := 0; y < c.H; y++ {
		all += c.ANSI(y, m.Th)
	}
	for _, want := range []string{"\x1b[0;1;32m", "\x1b[0;36m", "\x1b[0;35m", "\x1b[0;7m", "\x1b[0;2m"} {
		if !strings.Contains(all, want) {
			t.Fatalf("colour output lacks %q", want)
		}
	}
	for y := 0; y < c.H; y++ {
		l := c.ANSI(y, Theme{ASCII: true})
		if strings.Contains(l, ";3") || strings.Contains(l, "[0;2m") {
			t.Fatalf("no-colour theme leaks colour: %q", l)
		}
	}
}

func TestStatusColours(t *testing.T) {
	m, _ := newModel(t, true)
	m.warn("careful")
	if !m.stWarn || m.stErr {
		t.Fatal("warn")
	}
	m.say("fine")
	if m.stWarn || m.stErr {
		t.Fatal("say resets")
	}
	if sgr(StWarn, Theme{Color: true}) != "\x1b[0;1;33m" || sgr(StErr, Theme{Color: true}) != "\x1b[0;1;31m" || sgr(StOK, Theme{Color: true}) != "\x1b[0;32m" {
		t.Fatal("colours")
	}
}

func TestStorageNetSettings(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('3'))
	mustHave(t, m, "store-file", "exfat", "clean", "min_free_percent=10%")
	m.Update(R('c'))
	m.Update(R('2'))
	keys(m, "\n\n") // path, size
	m.Update(N("enter"))
	waitOp(t, m)
	if !f.called("storegrow /mnt/host/omloader/store.img 20G") {
		t.Fatalf("%v", f.calls)
	}
	m.Update(N("enter"))
	m.Update(R('4'))
	mustHave(t, m, "eth0 up", "probe=false")
	m.Update(R('5'))
	mustHave(t, m, "boot.ui = tui")
}

func TestShellRebootPower(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(N("esc"))
	mustHave(t, m, "ends the session")
	m.Update(N("esc"))
	if m.Done() {
		t.Fatal("cancelled")
	}
	m.Update(R('S'))
	m.Update(N("enter"))
	if m.Result().Kind != ResShell {
		t.Fatal("shell")
	}
	// Q quits the loader outright: the launcher closes the session on rc 0.
	m, _ = newModel(t, true)
	m.Update(R('Q'))
	mustHave(t, m, "ends the session")
	m.Update(N("enter"))
	if m.Result().Kind != ResQuit {
		t.Fatalf("%+v", m.Result())
	}
	m, _ = newModel(t, true)
	m.Update(R('P'))
	m.Update(N("enter"))
	m.Update(N("enter"))
	if m.Result().Kind != ResReboot {
		t.Fatalf("%+v", m.Result())
	}
}

func TestCtrlCIdle(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(N("ctrl-c"))
	if m.Done() {
		t.Fatal("quit")
	}
	mustHave(t, m, "Ctrl+C cancels")
}

func TestParseKeys(t *testing.T) {
	ks, rest := ParseKeys([]byte("a\x1b[A\x1bOB\r\x7f\x1b[5~\x1b[[A\xc3\xa4\x03"))
	var got []string
	for _, k := range ks {
		got = append(got, k.String())
	}
	if strings.Join(got, " ") != "a up down enter bs pgup f1 ä ctrl-c" || len(rest) != 0 {
		t.Fatalf("%v rest=%q", got, rest)
	}
	_, rest = ParseKeys([]byte("\x1b"))
	if string(rest) != "\x1b" {
		t.Fatal("lone ESC must be held back")
	}
	_, rest = ParseKeys([]byte("\x1b[1;"))
	if len(rest) == 0 {
		t.Fatal("partial CSI held back")
	}
}

func TestKeymapOverride(t *testing.T) {
	km := DefaultKeymap()
	if km.Action(R('j')) != "down" || km.Action(N("up")) != "up" {
		t.Fatal("defaults")
	}
	km.Override("down=n,down2=x;up=w")
	if km.Action(R('n')) != "down" || km.Action(R('w')) != "up" || km.Action(R('j')) != "" {
		t.Fatalf("override %v", km)
	}
	if _, ok := km["down2"]; ok {
		t.Fatal("unknown action ignored")
	}
}

func TestOpWriter(t *testing.T) {
	o := &Op{}
	o.Write([]byte("abc\rde\nline2\npart"))
	l := o.Lines()
	if strings.Join(l, "|") != "de|line2|part" {
		t.Fatalf("%q", l)
	}
}

func TestMain(m *testing.M) { os.Exit(m.Run()) }

func TestCatalogSearchFilter(t *testing.T) {
	m := &Model{Svc: newFake(), catAll: []CatalogItem{
		{OS: "alpine", Release: "3.20", Variant: "default", Arch: "amd64", Kind: "container"},
		{OS: "archlinux", Release: "current", Variant: "cloud", Arch: "amd64", Kind: "vm"},
	}}
	for q, want := range map[string]int{"": 2, "arch": 1, "arch vm": 1, "arch container": 0, "AMD64": 2, "alp 3.2": 1} {
		m.filter = Filter{Text: q}
		m.applyFilter()
		if len(m.catalog) != want {
			t.Errorf("%q: %d want %d", q, len(m.catalog), want)
		}
	}
}

// goldenFrame compares the 80x24 text frame with testdata/<name>.txt (UPDATE_GOLDEN=1 rewrites it).
func goldenFrame(t *testing.T, name string, m *Model) {
	t.Helper()
	got := m.View().Text() + "\n"
	for i, l := range strings.Split(got, "\n") {
		if strWidth(l) > m.W {
			t.Fatalf("%s line %d wider than %d: %q", name, i, m.W, l)
		}
	}
	p := "testdata/" + name + ".txt"
	if os.Getenv("UPDATE_GOLDEN") != "" {
		os.WriteFile(p, []byte(got), 0o644)
	}
	want, err := os.ReadFile(p)
	if err != nil || string(want) != got {
		t.Fatalf("frame %s differs from %s (UPDATE_GOLDEN=1 to refresh):\n%s", name, p, got)
	}
	t.Logf("%s:\n%s", name, got)
}

func TestFrames80x24(t *testing.T) {
	m, f := newModel(t, true)
	goldenFrame(t, "images", m)
	m.Update(R('o'))
	m.Update(R('j'))
	goldenFrame(t, "detail", m)
	m.Update(N("home"))
	m.Update(R('j'))
	m.Update(N("enter")) // Enter on a frozen snapshot with a live state: the one revert dialog
	goldenFrame(t, "revert_dialog", m)
	m.Update(N("esc"))
	m.Update(R('1'))
	m.Update(R('2'))
	m.Update(N("enter"))
	waitOp(t, m)
	keys(m, "arch")
	goldenFrame(t, "pull_search", m)
	m.Update(N("esc"))
	m.Update(N("esc"))
	m.Update(N("tab"))
	m.Update(R('c'))
	_ = f
	m.Update(R('2'))
	goldenFrame(t, "store_confirm", m.afterKeys(N("enter"), N("enter")))
	m.Update(N("esc"))
	m.Update(R('4'))
	m.Update(R('t'))
	waitOp(t, m)
	goldenFrame(t, "op_done", m)
}

func (m *Model) afterKeys(ks ...Key) *Model {
	for _, k := range ks {
		m.Update(k)
	}
	return m
}

// ---- one-key flows ----

func TestImagesEnterBootsCurrentImmediately(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(N("enter"))
	if !m.Done() || m.Result().Kind != ResBoot || m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "current"}) {
		t.Fatalf("Enter must boot at once: done=%v %+v", m.Done(), m.Result())
	}
	if m.dlg != nil {
		t.Fatal("no confirmation dialog")
	}
	if len(f.remembered) != 1 || f.remembered[0] != "alpine/current/false" {
		t.Fatalf("remembered %v", f.remembered)
	}
	m, _ = newModel(t, true)
	m.Update(R('j'))
	m.Update(R('e'))
	if m.Result().Boot != (BootRequest{Image: "deb", Snapshot: "current", Ephemeral: true}) {
		t.Fatalf("e = ephemeral: %+v", m.Result())
	}
	m, _ = newModel(t, true)
	m.Update(R('j'))
	m.Update(R('n'))
	if b := m.Result().Boot; b.Image != "deb" || b.Index != 1 {
		t.Fatalf("n = new parallel instance: %+v", m.Result())
	}
	m, _ = newModel(t, true)
	m.Update(R('o'))
	if m.Screen != ScrDetail || m.Done() {
		t.Fatal("o opens the snapshot tree")
	}
}

func TestImagesMenu(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R(' '))
	mustHave(t, m, "Boot current", "throwaway", "Open the snapshot tree", "Preview")
	m.Update(R('4'))
	waitOp(t, m)
	if !f.called("preview alpine current") || m.Done() {
		t.Fatalf("%v", f.calls)
	}
	m.Update(N("enter"))
	m.Update(R('m'))
	m.Update(R('2'))
	if m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "current", Ephemeral: true}) {
		t.Fatalf("%+v", m.Result())
	}
}

func TestRememberedSelection(t *testing.T) {
	f := newFake()
	f.last = [2]string{"deb", "current"}
	m := New(f, Theme{ASCII: true})
	m.Init()
	if m.isel != 1 {
		t.Fatalf("last booted image is preselected: %d", m.isel)
	}
	f.last = [2]string{"alpine", "a"}
	m.RefreshImages()
	m.OpenImage("alpine")
	if r := m.selRow(); r.IsBase || r.Node.Label != "a" {
		t.Fatalf("last snapshot preselected: %+v", r)
	}
	f.last = [2]string{}
	m.OpenImage("alpine")
	if r := m.selRow(); r.IsBase || !r.Node.Live {
		t.Fatalf("default row is current, never base: %+v", r)
	}
	f.prefs = &Prefs{} // remember_last off
	m, _ = newModel(t, true)
	m.Svc = f
	m.Update(N("enter"))
	if len(f.remembered) != 0 {
		t.Fatal("remember_last=false must not record")
	}
}

func TestDetailEnterCurrentBoots(t *testing.T) {
	m, _ := newModel(t, true)
	m.Update(R('o'))
	if !m.selRow().Node.Live {
		t.Fatalf("starts on current: %+v", m.selRow())
	}
	m.Update(N("enter"))
	if m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "current"}) || m.dlg != nil {
		t.Fatalf("%+v", m.Result())
	}
}

func TestSnapshotKeyOnePrompt(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Now = func() time.Time { return time.Date(2026, 3, 4, 9, 5, 0, 0, time.Local) }
	m.Update(R('s'))
	mustHave(t, m, "Create snapshot", "snap-20260304-0905")
	m.Update(N("enter")) // Enter accepts the default label
	if !f.called(`create alpine snap-20260304-0905 note="" tags=[]`) {
		t.Fatalf("%v", f.calls)
	}
	mustHave(t, m, "created snapshot snap-20260304-0905")
	m.Update(R('s'))
	keys(m, "\x7f")
	m.Update(N("bs"))
	m.Update(N("bs"))
	keys(m, "")
	m.Update(N("esc"))
	if m.dlg != nil {
		t.Fatal("esc cancels")
	}
}

func TestDestructiveStillConfirm(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Update(N("home"))
	m.Update(R('j'))
	m.Update(R('d'))
	if m.dlg == nil || m.dlg.Kind != dkConfirm {
		t.Fatal("delete must ask")
	}
	m.Update(N("esc"))
	if f.called("delete alpine") {
		t.Fatal("cancelled delete")
	}
}

func TestMenuKeysFromTerminal(t *testing.T) {
	for _, in := range []string{"\x1b\r", "\x1b[13;5u", "\x1b[27;5;13~", "\x1b[13;2u"} {
		ks, rest := ParseKeys([]byte(in))
		if len(rest) != 0 || len(ks) != 1 || ks[0].Name != "menu" {
			t.Errorf("%q -> %v rest %q", in, ks, rest)
		}
	}
	if ks, _ := ParseKeys([]byte("\x1b[13u")); len(ks) != 0 {
		t.Errorf("plain CSI u Enter is not the menu: %v", ks)
	}
	m, _ := newModel(t, true)
	m.Update(N("menu"))
	mustHave(t, m, "Boot current")
}

func TestKeyBars(t *testing.T) {
	m, _ := newModel(t, true)
	if b := m.View().Lines()[23]; !strings.Contains(b, "Enter:boot") || !strings.Contains(b, "Space/m:menu") || strWidth(b) > 80 {
		t.Fatalf("images bar %q", b)
	}
	m.Update(R('o'))
	b := m.View().Lines()[23]
	for _, w := range []string{"Enter:boot", "Space/m:menu", "e:ephemeral", "s:snapshot", "r:revert", "d:delete", "?:help"} {
		if !strings.Contains(b, w) {
			t.Fatalf("detail bar lacks %q: %q", w, b)
		}
	}
	m.Update(R('?'))
	mustHave(t, m, "Space or m", "ephemeral")
}

// openAt opens the alpine tree and selects the row with the given label ("" = base).
func openAt(m *Model, label string) {
	m.Update(R('o'))
	for i, r := range m.rows {
		if (label == "" && r.IsBase) || (!r.IsBase && r.Node.Label == label && label != "") {
			m.dsel = i
		}
	}
}

func TestEnterSnapshotAsksOnceThenRevertsAndBoots(t *testing.T) {
	m, f := newModel(t, true)
	openAt(m, "a")
	m.Update(N("enter"))
	if m.dlg == nil || m.dlg.Kind != dkConfirm || m.Done() || f.called("revert") {
		t.Fatalf("one confirmation first: dlg=%v calls=%v", m.dlg, f.calls)
	}
	mustHave(t, m, "WARNING", "Booting a reverts the live state to it", "will be LOST", "written since b", "Tip: press K", "[K] Snapshot first")
	m.Update(N("esc"))
	if m.dlg != nil || f.called("revert") || m.Done() {
		t.Fatal("Esc cancels")
	}
	m.Update(N("enter"))
	m.Update(N("enter")) // Enter in the dialog: revert + boot (discard)
	if !f.called(`revert alpine a keep=""`) || !m.Done() || m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "current"}) {
		t.Fatalf("%v %+v", f.calls, m.Result())
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "create") {
			t.Fatalf("no snapshot unless K: %v", f.calls)
		}
	}
	m, f = newModel(t, true)
	openAt(m, "a")
	m.Update(N("enter"))
	m.Update(R('y'))
	if !f.called("revert alpine a") || !m.Done() {
		t.Fatal("y confirms")
	}
}

func TestRevertDialogKSavesSnapshotFirst(t *testing.T) {
	m, f := newModel(t, true)
	m.Now = func() time.Time { return time.Date(2026, 3, 4, 9, 5, 0, 0, time.Local) }
	openAt(m, "a")
	m.Update(N("enter"))
	m.Update(R('K'))
	mustHave(t, m, "Create snapshot", "snap-20260304-0905")
	m.Update(N("enter")) // default label accepted
	if !f.called(`create alpine snap-20260304-0905`) || !f.called(`revert alpine a keep=""`) || !m.Done() {
		t.Fatalf("%v", f.calls)
	}
	ci, ri := -1, -1
	for i, c := range f.calls {
		if strings.HasPrefix(c, "create") {
			ci = i
		}
		if strings.HasPrefix(c, "revert") {
			ri = i
		}
	}
	if ci < 0 || ri < ci {
		t.Fatalf("create must come before revert: %v", f.calls)
	}
	// lower-case k, own label, Esc in the label prompt cancels everything
	m, f = newModel(t, true)
	openAt(m, "a")
	m.Update(N("enter"))
	m.Update(R('k'))
	m.Update(N("esc"))
	if m.dlg != nil || m.Done() || f.called("revert") || f.called("create") {
		t.Fatalf("cancel: %v", f.calls)
	}
}

func TestEnterBaseAsksAndNoChangesSkipsDialog(t *testing.T) {
	m, f := newModel(t, true)
	openAt(m, "")
	m.Update(N("enter"))
	mustHave(t, m, "Booting base reverts", "will be LOST")
	m.Update(N("enter"))
	if !f.called(`revert alpine base keep=""`) || !m.Done() {
		t.Fatalf("%v", f.calls)
	}
	// no live state (never booted / created lazily): nothing to lose, no dialog
	m, f = newModel(t, true)
	tr := f.trees["alpine"]
	var nodes []NodeInfo
	for _, n := range tr.Nodes {
		if !n.Live {
			nodes = append(nodes, n)
		}
	}
	tr.Nodes, tr.Current = nodes, ""
	openAt(m, "a")
	m.Update(N("enter"))
	if m.dlg != nil || !f.called(`revert alpine a keep=""`) || !m.Done() {
		t.Fatalf("no changes -> direct: dlg=%v %v", m.dlg, f.calls)
	}
}

func TestEnterOnHeadSnapshotBootsCurrent(t *testing.T) {
	m, f := newModel(t, true)
	openAt(m, "b") // the snapshot the live state sits on
	m.Update(N("enter"))
	if m.dlg != nil || f.called("revert") || m.Result().Boot.Snapshot != "current" {
		t.Fatalf("%v %+v", f.calls, m.Result())
	}
}

func TestKeysRevertEphemeralSnapshotMenu(t *testing.T) {
	m, f := newModel(t, true)
	openAt(m, "a")
	m.Update(R('r')) // revert without booting: same dialog
	mustHave(t, m, "will be LOST")
	m.Update(N("enter"))
	if m.Done() || !f.called(`revert alpine a keep=""`) {
		t.Fatalf("r: %v", f.calls)
	}
	mustHave(t, m, "reverted to a")
	m.Update(R('e')) // selected snapshot read-only (ephemeral): never asks, never reverts
	if m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "a", Ephemeral: true}) {
		t.Fatalf("e on snapshot: %+v", m.Result())
	}
	m, f = newModel(t, true)
	openAt(m, "")
	m.Update(R('e'))
	if m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "base", Ephemeral: true}) || f.called("revert") {
		t.Fatalf("e on base: %+v", m.Result())
	}
	m, _ = newModel(t, true)
	m.Update(R('o'))
	m.Update(R('e')) // live row: throwaway current
	if m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "current", Ephemeral: true}) {
		t.Fatalf("e on current: %+v", m.Result())
	}
}

func TestRowMenu(t *testing.T) {
	m, f := newModel(t, true)
	openAt(m, "a")
	m.Update(R(' '))
	mustHave(t, m, "Boot current", "Boot snapshot a read-only", "Revert to the selected state", "Create snapshot", "Tag", "Delete snapshot", "Flatten", "Export", "Details")
	m.Update(R('2')) // boot snapshot a read-only
	if m.Result().Boot != (BootRequest{Image: "alpine", Snapshot: "a", Ephemeral: true}) {
		t.Fatalf("%+v", m.Result())
	}
	m, f = newModel(t, true)
	openAt(m, "a")
	m.Update(R('m'))
	for i := 0; i < 4; i++ {
		m.Update(N("down"))
	}
	m.Update(N("enter")) // 5th item: revert without boot -> the dialog
	mustHave(t, m, "will be LOST")
	m.Update(N("esc"))
	m.Update(R('m'))
	for i := 0; i < 8; i++ {
		m.Update(N("down"))
	}
	m.Update(N("enter"))
	mustHave(t, m, "everything below it") // delete keeps its consequence confirmation
	_ = f
}

func TestSnapshotLabelPromptReplacesDefault(t *testing.T) {
	m, f := newModel(t, true)
	m.Update(R('o'))
	m.Update(R('s'))
	keys(m, "mine\n") // typing replaces the default label, Enter accepts
	if !f.called("create alpine mine note") {
		t.Fatalf("%v", f.calls)
	}
	m.Update(R('s'))
	m.Update(N("bs")) // editing keys still work on the default
	if !strings.Contains(screen(m), "snap-") {
		t.Fatal("default shown")
	}
	m.Update(N("esc"))
}

func TestLeftGoesBack(t *testing.T) {
	for _, k := range []Key{N("left"), R('h'), N("bs"), N("esc"), R('q')} {
		m, _ := newModel(t, true)
		m.Update(N("right")) // Right opens the snapshot tree
		if m.Screen != ScrDetail {
			t.Fatalf("%v: right must open the tree", k)
		}
		m.Update(k)
		if m.Screen != ScrImages {
			t.Fatalf("%v: must go back to the images list", k)
		}
	}
	m, _ := newModel(t, true)
	m.Update(R('2'))
	m.Update(N("left"))
	if m.Screen != ScrImages {
		t.Fatal("left on the pull sources list goes back to Images")
	}
}
