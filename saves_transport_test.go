package main

import (
	"crypto/tls"
	"testing"
)

func TestComponentALPN(t *testing.T) {
	base := &tls.Config{NextProtos: []string{"h2", "http/1.1"}}
	const upload = "scsi-upload.lp1.scsi.srv.nintendo.net"
	for _, tc := range []struct {
		name      string
		protocols []string
		override  bool
	}{
		{upload, base.NextProtos, true}, {upload, []string{"h2"}, false}, {upload, nil, false},
		{"scsi-download.lp1.scsi.srv.nintendo.net", base.NextProtos, false},
		{"storage.hac.lp1.scsi.srv.nintendo.net", base.NextProtos, false},
	} {
		c, err := clientCertFor(&tls.ClientHelloInfo{ServerName: tc.name, SupportedProtos: tc.protocols}, base)
		if err != nil || (c != nil) != tc.override {
			t.Fatalf("%s: override=%t err=%v", tc.name, c != nil, err)
		}
		if c != nil && (len(c.NextProtos) != 1 || c.NextProtos[0] != "http/1.1" || c.ClientAuth != tls.NoClientCert) {
			t.Fatal("unexpected upload config")
		}
	}
	if base.NextProtos[0] != "h2" {
		t.Fatal("modified shared configuration")
	}
}
