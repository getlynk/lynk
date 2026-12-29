package site

import (
	"archive/tar"
	"bytes"
	"io"
	"strings"
	"testing"
)

func TestDesktopRefusesUnsupportedACL(t *testing.T) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	must(t, tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, PAXRecords: map[string]string{"SCHILY.acl.access": "user::rwx,group::---,other::---"}}))
	must(t, tw.Flush())
	v := entry{Path: ".", Type: "d"}
	must(t, copyRecord(&b, io.Discard, &v))
	must(t, fits(false, v))
	if e := fits(true, v); e == nil || !strings.Contains(e.Error(), "ACL") {
		t.Fatal("did not refuse an unsupported ACL", e)
	}
	if fits(false, entry{UserAttrs: "{}"}) == nil {
		t.Fatal("did not refuse user attributes elsewhere")
	}
}
