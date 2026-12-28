package network

import "testing"

func TestParseDockerPublish(t *testing.T) {
	cases := []struct {
		in   string
		want PortMapping
	}{
		{"8080:80", PortMapping{HostPort: 8080, ContainerPort: 80, Protocol: "tcp"}},
		{"127.0.0.1:9000:443", PortMapping{HostPort: 9000, ContainerPort: 443, Protocol: "tcp", HostIP: "127.0.0.1"}},
		{"0.0.0.0:9000:443", PortMapping{HostPort: 9000, ContainerPort: 443, Protocol: "tcp", HostIP: "0.0.0.0"}},
		{"53:53/udp", PortMapping{HostPort: 53, ContainerPort: 53, Protocol: "udp"}},
		{"80", PortMapping{HostPort: 80, ContainerPort: 80, Protocol: "tcp"}},
	}
	for _, tc := range cases {
		got, err := ParseDockerPublish(tc.in)
		if err != nil {
			t.Fatalf("%q: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("%q: got %+v want %+v", tc.in, got, tc.want)
		}
	}
}

func TestParseDockerPublishErrors(t *testing.T) {
	for _, in := range []string{"", "x:y", "1:2:3:4", "0:80", "80:0", "80/tcp/extra", "notanip:8080:80", "999.0.0.1:8080:80"} {
		if _, err := ParseDockerPublish(in); err == nil {
			t.Fatalf("expected error for %q", in)
		}
	}
}
