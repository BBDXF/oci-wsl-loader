package main

import "testing"

func TestVhdDrive(t *testing.T) {
	base := "\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Lxss\\{a}\r\n    BasePath    REG_SZ    C:\\mycode\\wsl_os\\andy\r\n\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Lxss\\{b}\r\n    BasePath    REG_SZ    \\\\?\\d:\\wsl\\oci\r\n"
	names := "\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Lxss\\{a}\r\n    DistributionName    REG_SZ    andy\r\n\r\nHKEY_CURRENT_USER\\Software\\Microsoft\\Windows\\CurrentVersion\\Lxss\\{b}\r\n    DistributionName    REG_SZ    oci-wsl-loader\r\n"
	if got := vhdDrive(base, names, "oci-wsl-loader"); got != "D:" {
		t.Fatalf("%q", got)
	}
	if got := vhdDrive(base, names, "andy"); got != "C:" {
		t.Fatalf("%q", got)
	}
	if got := vhdDrive(base, names, "nope"); got != "" {
		t.Fatalf("%q", got)
	}
}
