package devd

import "sort"

// Pairing says how the USB2/USB3 paths of a connector were matched.
const (
	PairPeer      = "peer"      // kernel sysfs `peer` link (firmware _PLD)
	PairHeuristic = "heuristic" // same controller + same port number (UNVERIFIED), or same port of paired hubs
	PairNone      = "none"      // single path
)

// Connector is one physical connector: one or two sysfs port paths (HS first, SS second).
type Connector struct {
	ID         string   `json:"id"` // first path
	Paths      []string `json:"paths"`
	Pair       string   `json:"pair"`
	Unverified bool     `json:"unverified,omitempty"`
	Depth      int      `json:"depth"` // 0 = root hub port
	Hub        string   `json:"hub"`   // HS-side hub device name
}

// BuildConnectors groups ports into connectors. Order: sorted by ID.
func BuildConnectors(t *Topology) []*Connector {
	byPath := map[string]*Connector{}
	var out []*Connector
	depth := func(p string) int {
		d := 0
		for _, c := range p {
			if c == '.' {
				d++
			}
		}
		return d
	}
	// root ports of a controller by number, for the heuristic
	type key struct {
		ctrl string
		num  int
	}
	rootByKey := map[key][]*Port{}
	for _, p := range t.Ports {
		if t.Devices[p.Hub] != nil && t.Devices[p.Hub].RootHub {
			k := key{t.Controller[p.Bus], p.Num}
			rootByKey[k] = append(rootByKey[k], p)
		}
	}
	paths := t.SortedPortPaths()
	sort.SliceStable(paths, func(i, j int) bool { return depth(paths[i]) < depth(paths[j]) })
	for _, path := range paths {
		if byPath[path] != nil {
			continue
		}
		p := t.Ports[path]
		c := &Connector{Paths: []string{path}, Pair: PairNone, Depth: depth(path), Hub: p.Hub}
		var partner *Port
		if q := t.Ports[p.Peer]; q != nil && byPath[q.Path] == nil && t.IsSS(q) != t.IsSS(p) {
			partner, c.Pair = q, PairPeer
		} else if p.Peer == "" {
			partner = heuristicPartner(t, p, byPath, rootByKey[key{t.Controller[p.Bus], p.Num}])
			if partner != nil {
				c.Pair, c.Unverified = PairHeuristic, true
			}
		}
		if partner != nil {
			if t.IsSS(p) { // HS first
				c.Paths = []string{partner.Path, path}
				c.Hub = partner.Hub
			} else {
				c.Paths = []string{path, partner.Path}
			}
			byPath[partner.Path] = c
		}
		c.ID = c.Paths[0]
		byPath[path] = c
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return pathLess(out[i].ID, out[j].ID) })
	return out
}

func heuristicPartner(t *Topology, p *Port, byPath map[string]*Connector, rootSame []*Port) *Port {
	h := t.Devices[p.Hub]
	if h == nil {
		return nil
	}
	if h.RootHub {
		for _, q := range rootSame {
			if q.Path != p.Path && q.Peer == "" && byPath[q.Path] == nil && t.IsSS(q) != t.IsSS(p) {
				return q
			}
		}
		return nil
	}
	// downstream: the hub sits on a connector whose other path also holds a hub with a same-numbered port
	pc := byPath[p.Hub] // hub's own path is a port path of the parent connector
	if pc == nil || len(pc.Paths) < 2 {
		return nil
	}
	for _, other := range pc.Paths {
		if other == p.Hub {
			continue
		}
		if q := t.Ports[PortPath(other, p.Num)]; q != nil && byPath[q.Path] == nil && t.IsSS(q) != t.IsSS(p) {
			return q
		}
	}
	return nil
}
