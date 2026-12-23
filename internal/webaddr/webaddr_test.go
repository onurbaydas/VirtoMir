package webaddr

import "testing"

func TestBase(t *testing.T) {
	for _, s := range []string{"https://s3.example.com", "http://10.0.0.5:9000", "https://[fd00::1]:8420", "https://rancher.lab/k8s/clusters/c-1", "HTTPS://host/", "http://my_host", "https://bücher.example"} {
		if err := Base(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "host", "file:///etc/passwd", "gopher://h", "https://", "https:///x", "https://a@b", "https://h?x=", "https://h#", "https://h:port", "https://h\\@evil", "https://h/a b", "https://h\nx", "https://h/\r\nx"} {
		if Base(s) == nil {
			t.Errorf("%q passed", s)
		}
	}
}

func TestFull(t *testing.T) {
	for _, s := range []string{"https://hc-ping.com/abc", "http://kuma:3001/api/push/x?status=up&msg=OK now", "https://user:pw@host/x", "https://host?x=1"} {
		if err := Full(s); err != nil {
			t.Errorf("%s: %v", s, err)
		}
	}
	for _, s := range []string{"", "ftp://h/x", "https:///x", "https://h\\x", "https://h/\nx"} {
		if Full(s) == nil {
			t.Errorf("%q passed", s)
		}
	}
}
