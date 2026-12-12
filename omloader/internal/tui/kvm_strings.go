package tui

// KVMStrings are the UI strings of the KVM and VM-ports screens (kept apart from strings.go; part of Strings).
type KVMStrings struct {
	Title, PortsTitle                                     string
	HintKVM, HintPorts, HintLearn                         string
	NoKVMImage, NoSvc                                     string
	AddonHdr, AddonAttached, AddonDetached, AddonMissing  string
	AttachAsk, DetachAsk, AttachTitle, DetachTitle        string
	DoctorHdr, DoctorOK, DoctorWarn, DoctorFail           string
	PlanHdr, DisplayHdr                                   string
	DispLocal, DispVFIO                                   string
	MarkVM, ImgLine                                       string
	PortsOnlyRunning, PortsNone                           string
	PortsHdr, PortsCols                                   string
	LearnTitle, LearnWait, LearnFound, LearnNameField     string
	LearnNameTitle, LearnSaved, LearnNoMachine, LearnFail string
	LearnTableOnly                                        string
	OptoutAsk, OptoutTableNote, RemoveAsk, Removed        string
	StateEmpty, StateConn, StateExcl, StateOpt, StateOver string
	NoteStopped, NoteFailed                               string
	MenuKVM, HintImages                                   string
	HelpTitle                                             string
	HelpLines                                             []string
}

func englishKVM() KVMStrings {
	return KVMStrings{
		MenuKVM: "KVM screen (add-on, doctor, plan, ports)...", HintImages: "Enter:boot  o:snapshots  Space/m:menu  e:ephemeral  K:KVM  r:refresh  ?:help",
		Title: "KVM", PortsTitle: "VM ports",
		HintKVM:    "a:add-on attach/detach  p:VM ports  n:next image  r:refresh  Esc:back  ?:help",
		HintPorts:  "a:assign  o:opt-out  x:remove  r:refresh  Esc:back  ?:help",
		HintLearn:  "Plug a device into the port to assign  Esc:cancel",
		NoKVMImage: "No kvm-vm image found. Import one with `omloader import kvm-vm`.",
		NoSvc:      "This build has no kvm-vm support.",
		AddonHdr:   "Add-on (kvm.sqfs)", AddonAttached: "attached", AddonDetached: "detached", AddonMissing: "kvm.sqfs not found",
		AttachAsk: "Attach the kvm add-on (mounts kvm.sqfs and overlays /usr)?", DetachAsk: "Detach the kvm add-on?",
		AttachTitle: "Attach add-on", DetachTitle: "Detach add-on",
		DoctorHdr: "Doctor (kvm doctor)", DoctorOK: "ok", DoctorWarn: "WARN", DoctorFail: "FAIL",
		PlanHdr: "Resource plan", DisplayHdr: "Display",
		DispLocal: "local   (cage + QEMU SDL on the host console)", DispVFIO: "vfio    unavailable (GPU passthrough is not implemented)",
		MarkVM: "[VM]", ImgLine: "kvm-vm: profile=%s firmware=%s size=%s   K: KVM screen",
		PortsOnlyRunning: "USB forwarding is active only while a VM runs. Nothing is forwarded from this screen.",
		PortsNone:        "No USB ports found.",
		PortsHdr:         "Policy (this machine): %s   machine id: %s",
		PortsCols:        "PORT        PAIR   DEVICE                       STATE      ALL TBL",
		LearnTitle:       "Assign port", LearnWait: "Plug a device into the physical port you want to assign.",
		LearnFound:     "Detected: %s (paths %s, %s)",
		LearnNameField: "Name", LearnNameTitle: "Name this port", LearnSaved: "Saved port %q (slot %d) to boot.yaml; used the next time a kvm-vm starts.",
		LearnNoMachine: "No machine id (DMI product_uuid) or no config file: cannot save a port table.",
		LearnFail:      "port detection failed",
		LearnTableOnly: "Assign is for a port table only; policy all already forwards every port (opt out per port with o).",
		OptoutAsk:      "Exclude this port from forwarding?", OptoutTableNote: "A port table is created: with a table only the listed ports are forwarded (policy table).",
		RemoveAsk: "Remove this port from the table?", Removed: "Removed.",
		StateEmpty: "empty", StateConn: "connected", StateExcl: "excluded", StateOpt: "opt-out", StateOver: "overflow",
		NoteStopped: "kvm-vm %s stopped.", NoteFailed: "kvm-vm %s failed (rc=%d)",
		HelpTitle: "KVM / VM ports",
		HelpLines: []string{
			"K (Images)   KVM screen: add-on status, doctor, resource plan of the selected kvm-vm, display mode",
			"  a attach / detach the add-on     p VM ports     n next kvm-vm image     r refresh     Esc back",
			"VM ports      physical USB connectors (HS+SS pair) from `omloader devd ports`; read-only view of what a VM would",
			"  forward under policy all / table. USB forwarding exists only while a kvm-vm runs; the TUI never starts it.",
			"  a assign: plug a device, name it, saved to boot.yaml kvm.ports.tables.<machine-id>   o opt-out   x remove",
		},
	}
}
