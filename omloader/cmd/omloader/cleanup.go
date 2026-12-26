// Cleanup of images, parallel instances and the download cache: the logic behind
// `omloader images rm`, `omloader instance rm` and the TUI Storage > cleanup list.
package main

import (
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"omloader/internal/cache"
	"omloader/internal/config"
	"omloader/internal/snapmgr"
)

func init() { m4Commands["instance"] = runInstance }

// Cleanup item kinds.
const (
	cleanImage    = "image"    // an image directory (healthy or broken)
	cleanInstance = "instance" // instance <image>-<suffix>: its snapshot tree
	cleanOrphan   = "orphan"   // snapshot tree of an image that no longer exists
	cleanCache    = "cache"    // download cache
)

// cleaner locates the three stores a cleanup touches.
type cleaner struct {
	cfgPath, imagesRoot, snapRoot, dataRoot string
}

func (c cleaner) data() string {
	if c.dataRoot != "" {
		return c.dataRoot
	}
	return filepath.Join(filepath.Dir(c.snapRoot), "data")
}

// cleanEntry is one removable thing.
type cleanEntry struct {
	Kind    string
	Name    string   // image name | "<image>-<suffix>" snapshot key | cache dir
	Image   string   // owning image (instance / orphan)
	Suffix  string   // instance suffix ("" = the default instance)
	Size    int64    // bytes
	Problem string   // why an image is broken ("" = healthy)
	Running bool     // a guest of it is up: not removable
	Deps    []string // snapshot trees that go with an image (its own + instances)
}

func dirSize(p string) int64 {
	var n int64
	filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, e := d.Info(); e == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}

// instanceOf splits a snapshot directory name into (image, suffix) when it is
// "<image>-<suffix>" of a known image; an exact image name wins over that
// reading (snapmgr.SplitKey: suffix "" = the default instance).
func instanceOf(dir string, images map[string]bool) (string, string, bool) {
	return snapmgr.SplitKey(dir, func(name string) bool { return images[name] })
}

// imageSet is the set of base image names (directories under imagesRoot): the
// isImage predicate of snapmgr.SplitKey.
func (c cleaner) imageSet() map[string]bool {
	images := map[string]bool{}
	if ents, err := os.ReadDir(c.imagesRoot); err == nil {
		for _, e := range ents {
			if e.IsDir() {
				images[e.Name()] = true
			}
		}
	}
	return images
}

// inSet adapts a name set to the isImage func snapmgr.SplitKey / CheckInstance take.
func inSet(images map[string]bool) func(string) bool {
	return func(name string) bool { return images[name] }
}

func (c cleaner) imageProblem(name string) string {
	dir := filepath.Join(c.imagesRoot, name)
	yml := filepath.Join(dir, "image.yaml")
	if !fileExists(yml) {
		return "no image.yaml (incomplete download?)"
	}
	res, err := config.Load(c.cfgPath, yml)
	if err != nil {
		return "invalid image.yaml: " + firstLine(err.Error())
	}
	if b := res.Image.Base; b != "" && !strings.Contains(b, "://") {
		if !filepath.IsAbs(b) {
			b = filepath.Join(dir, b)
		}
		if _, err := os.Stat(b); err != nil {
			return "base image file missing"
		}
	}
	return ""
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 80 {
		s = s[:80] + "..."
	}
	return s
}

// running reports whether a guest of the snapshot key is up.
func running(key string) bool { return instanceBusy(filepath.Join("/newroot", key)) }

// list returns every image, instance, orphan snapshot tree and the cache.
func (c cleaner) list() ([]cleanEntry, error) {
	var out []cleanEntry
	images := c.imageSet()
	ents, err := os.ReadDir(c.imagesRoot)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	snaps, _ := os.ReadDir(c.snapRoot)
	deps := map[string][]string{}
	for _, e := range snaps {
		if !e.IsDir() {
			continue
		}
		img, sfx, ok := instanceOf(e.Name(), images)
		sz := dirSize(filepath.Join(c.snapRoot, e.Name()))
		switch {
		case !ok:
			out = append(out, cleanEntry{Kind: cleanOrphan, Name: e.Name(), Size: sz, Running: running(e.Name())})
		default:
			deps[img] = append(deps[img], e.Name())
			out = append(out, cleanEntry{Kind: cleanInstance, Name: e.Name(), Image: img, Suffix: sfx, Size: sz, Running: running(e.Name())})
		}
	}
	var imgs []cleanEntry
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		ce := cleanEntry{Kind: cleanImage, Name: e.Name(), Image: e.Name(), Size: dirSize(filepath.Join(c.imagesRoot, e.Name())), Problem: c.imageProblem(e.Name()), Deps: deps[e.Name()]}
		sort.Strings(ce.Deps)
		for _, d := range ce.Deps {
			if running(d) {
				ce.Running = true
			}
		}
		imgs = append(imgs, ce)
	}
	out = append(imgs, out...)
	if cfg, err := loadCfg(c.cfgPath); err == nil {
		if es, _ := (&cache.Cache{Dir: cfg.Cache.Path}).List(); len(es) > 0 {
			var n int64
			for _, e := range es {
				n += e.Size
			}
			out = append(out, cleanEntry{Kind: cleanCache, Name: cfg.Cache.Path, Size: n})
		}
	}
	return out, nil
}

// createInstance allocates instance `name` of image ("" = the next free
// number), checks the suffix against the base image names and the instances
// already on disk, and creates the instance's (empty) snapshot tree.
func (c cleaner) createInstance(image, name string) (string, error) {
	images := c.imageSet()
	if !images[image] {
		return "", fmt.Errorf("no image %s", image)
	}
	// The default instance always exists (it is the image itself); the rest
	// are the snapshot trees on disk with this image's prefix.
	used := map[string]bool{"": true}
	taken := func(key string) bool { return fileExists(filepath.Join(c.snapRoot, key, "tree.json")) }
	if ents, err := os.ReadDir(c.snapRoot); err == nil {
		for _, e := range ents {
			if !e.IsDir() || !fileExists(filepath.Join(c.snapRoot, e.Name(), "tree.json")) {
				continue
			}
			if img, sfx, ok := instanceOf(e.Name(), images); ok && img == image {
				used[sfx] = true
			}
		}
	}
	suffix := name
	if suffix == "" {
		suffix = snapmgr.NextSuffix(used)
	}
	if err := snapmgr.CheckInstance(image, suffix, inSet(images), taken); err != nil {
		return "", err
	}
	key := snapmgr.Key(image, suffix)
	st, err := snapmgr.Open(c.snapRoot, key, true)
	if err != nil {
		return "", err
	}
	if res, err := config.Load(c.cfgPath, filepath.Join(c.imagesRoot, image, "image.yaml")); err == nil {
		st.WithImage(res, filepath.Join(c.imagesRoot, image))
	}
	return key, st.Save()
}

// removeInstance deletes the snapshot tree of instance image-SUFFIX (and, with
// withData, its data volumes). The default instance (suffix "") is the image
// itself: `images rm` removes it.
func (c cleaner) removeInstance(image, suffix string, withData bool) error {
	if suffix == "" {
		return fmt.Errorf("instance name required (the default instance is the image itself: use images rm)")
	}
	if err := snapmgr.CheckSuffix(suffix); err != nil {
		return err
	}
	key := snapmgr.Key(image, suffix)
	if err := c.removeSnapDir(key); err != nil {
		return err
	}
	if withData {
		if err := os.RemoveAll(filepath.Join(c.data(), key)); err != nil {
			return err
		}
	}
	return nil
}

func (c cleaner) removeSnapDir(key string) error {
	if strings.ContainsAny(key, "/\\") || key == "" || key == "." || key == ".." {
		return fmt.Errorf("bad name %q", key)
	}
	if running(key) {
		return fmt.Errorf("%s is running: shut it down first", key)
	}
	dir := filepath.Join(c.snapRoot, key)
	if !fileExists(dir) {
		return fmt.Errorf("no snapshot tree %s", dir)
	}
	return os.RemoveAll(dir)
}

// removeImage deletes an image. It refuses while a guest runs, and while the
// image still has snapshot trees / instances unless withData is set (then those
// and its data volumes go too).
func (c cleaner) removeImage(name string, withData bool) error {
	if strings.ContainsAny(name, "/\\") || name == "" || name == "." || name == ".." {
		return fmt.Errorf("bad image name %q", name)
	}
	dir := filepath.Join(c.imagesRoot, name)
	if !fileExists(dir) {
		return fmt.Errorf("no image %s", name)
	}
	all, err := c.list()
	if err != nil {
		return err
	}
	var deps []string
	for _, e := range all {
		if e.Kind == cleanImage && e.Name == name {
			deps = e.Deps
		}
	}
	for _, d := range deps {
		if running(d) {
			return fmt.Errorf("%s is running: shut it down first", d)
		}
	}
	if len(deps) > 0 && !withData {
		return fmt.Errorf("image %s still has snapshot trees / instances (%s): remove them first or pass --with-data", name, strings.Join(deps, ", "))
	}
	if withData {
		for _, d := range deps {
			if err := os.RemoveAll(filepath.Join(c.snapRoot, d)); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(filepath.Join(c.data(), name)); err != nil {
			return err
		}
	}
	return os.RemoveAll(dir)
}

// removeEntry applies a list entry's removal.
func (c cleaner) removeEntry(e cleanEntry, withData bool) error {
	switch e.Kind {
	case cleanImage:
		return c.removeImage(e.Name, withData)
	case cleanInstance, cleanOrphan:
		return c.removeSnapDir(e.Name)
	case cleanCache:
		cfg, err := loadCfg(c.cfgPath)
		if err != nil {
			return err
		}
		_, err = (&cache.Cache{Dir: cfg.Cache.Path}).Clear()
		return err
	}
	return fmt.Errorf("unknown cleanup kind %q", e.Kind)
}

// ---- CLI ----

// cleanerFlags registers the common root flags and returns a resolver.
func cleanerFlags(fl *flag.FlagSet) func() (cleaner, error) {
	cfgp := fl.String("c", "", "global omloader.yaml")
	ir := fl.String("images-root", "", "images root (default storage.images.path)")
	sr := fl.String("snap-root", "", "snapshots root (default storage.snapshots.path)")
	dr := fl.String("data-root", "", "data volumes root (default <snap-root>/../data)")
	return func() (cleaner, error) {
		c, err := loadCfg(*cfgp)
		if err != nil {
			return cleaner{}, err
		}
		env := loaderEnv()
		root, snaps := resolveImagesRoot(c, *ir), *sr
		if snaps == "" {
			snaps = c.Storage.Snapshots.Path
			if env["SNAPOK"] == "1" {
				snaps = "/mnt/snap/snapshots"
			}
		}
		return cleaner{cfgPath: *cfgp, imagesRoot: root, snapRoot: snaps, dataRoot: *dr}, nil
	}
}

// runImagesRm: omloader images rm NAME [--with-data] [roots]
func runImagesRm(args []string, out, errw io.Writer) int {
	fl := flag.NewFlagSet("images rm", flag.ContinueOnError)
	fl.SetOutput(errw)
	with := fl.Bool("with-data", false, "also delete the image's snapshot trees, instances and data volumes")
	resolve := cleanerFlags(fl)
	pos, err := parse(fl, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintln(errw, "usage: omloader images rm NAME [--with-data] [--images-root D] [--snap-root D] [--data-root D] [-c omloader.yaml]")
		return 1
	}
	cl, err := resolve()
	if err == nil {
		err = cl.removeImage(pos[0], *with)
	}
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	fmt.Fprintf(out, "removed image %s\n", pos[0])
	return 0
}

// runInstance: omloader instance create|list|rm (ls = alias for list)
func runInstance(args []string, out, errw io.Writer) int {
	usage := `usage: omloader instance create IMAGE [NAME] [--images-root D] [--snap-root D] [-c omloader.yaml]   (no NAME: the next free number)
       omloader instance list [--image X] [--images-root D] [--snap-root D] [-c omloader.yaml]
       omloader instance rm IMAGE SUFFIX [--with-data] [--images-root D] [--snap-root D] [-c omloader.yaml]
`
	if len(args) < 1 || (args[0] != "create" && args[0] != "list" && args[0] != "ls" && args[0] != "rm") {
		fmt.Fprint(errw, usage)
		return 1
	}
	op := args[0]
	fl := flag.NewFlagSet("instance "+op, flag.ContinueOnError)
	fl.SetOutput(errw)
	resolve := cleanerFlags(fl)
	only := fl.String("image", "", "list: only this image")
	withData := fl.Bool("with-data", false, "rm: also delete the instance's data volumes")
	pos, err := parse(fl, args[1:])
	if err != nil {
		return 1
	}
	cl, err := resolve()
	if err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	if op == "list" || op == "ls" {
		all, err := cl.list()
		if err != nil {
			fmt.Fprintln(errw, "error:", err)
			return 1
		}
		for _, e := range all {
			if e.Kind == cleanInstance && (*only == "" || e.Image == *only) {
				st := "stopped"
				if e.Running {
					st = "running"
				}
				fmt.Fprintf(out, "%-28s %-8s %s\n", e.Name, st, humanSize(e.Size))
			}
		}
		return 0
	}
	if op == "create" {
		if len(pos) != 1 && len(pos) != 2 {
			fmt.Fprint(errw, usage)
			return 1
		}
		name := ""
		if len(pos) == 2 {
			name = pos[1]
		}
		key, err := cl.createInstance(pos[0], name)
		if err != nil {
			fmt.Fprintln(errw, "error:", err)
			return 1
		}
		fmt.Fprintf(out, "created instance %s\n", key)
		return 0
	}
	// rm
	if len(pos) != 2 {
		fmt.Fprint(errw, usage)
		return 1
	}
	if err := cl.removeInstance(pos[0], pos[1], *withData); err != nil {
		fmt.Fprintln(errw, "error:", err)
		return 1
	}
	fmt.Fprintf(out, "removed instance %s\n", snapmgr.Key(pos[0], pos[1]))
	return 0
}
