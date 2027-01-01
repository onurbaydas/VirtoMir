package envs

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// Facts are what a Linux machine is like: compared before and after a change.
type Facts struct {
	System   string            `json:"system,omitempty"`
	Kernel   string            `json:"kernel,omitempty"`
	Packages map[string]string `json:"packages,omitempty"` // name → version
	Services []string          `json:"services,omitempty"` // running
	Failed   []string          `json:"failed,omitempty"`   // failed units
	Ports    []string          `json:"ports,omitempty"`    // tcp/443
}

// factsScript prints sections; every tool it uses may be missing.
const factsScript = `PATH=/usr/sbin:/usr/bin:/sbin:/bin; export PATH LC_ALL=C
echo '#system'; ( . /etc/os-release 2>/dev/null && echo "$PRETTY_NAME" )
echo '#kernel'; uname -r
echo '#packages'
if command -v dpkg-query >/dev/null 2>&1; then dpkg-query -W -f '${db:Status-Status} ${binary:Package} ${Version}\n' | sed -n 's/^installed //p'
elif command -v rpm >/dev/null 2>&1; then rpm -qa --qf '%{NAME}.%{ARCH} %{VERSION}-%{RELEASE}\n'
elif command -v apk >/dev/null 2>&1; then apk list -I 2>/dev/null | sed -n 's/^\([^ ]*\)-\([0-9][^ -]*-r[0-9]*\) .*/\1 \2/p'
elif command -v pacman >/dev/null 2>&1; then pacman -Q
fi
if command -v systemctl >/dev/null 2>&1; then
echo '#services'; systemctl list-units --type=service --state=running --plain --no-legend --no-pager | awk '{print $1}'
echo '#failed'; systemctl list-units --state=failed --plain --no-legend --no-pager | awk '{print $1}'
fi
echo '#ports'; if command -v ss >/dev/null 2>&1; then ss -Hltn | awk '{print "tcp " $4}'; ss -Hlun | awk '{print "udp " $4}'; fi
exit 0
`

func parseFacts(out string) Facts {
	f := Facts{Packages: map[string]string{}}
	ports := map[string]bool{}
	section := ""
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			section = line[1:]
			continue
		}
		if line == "" {
			continue
		}
		a, b, _ := strings.Cut(line, " ")
		switch section {
		case "system":
			f.System = cut(line, 200)
		case "kernel":
			f.Kernel = cut(line, 200)
		case "packages":
			if old := f.Packages[a]; old != "" { // several kernels are installed side by side
				b = old + ", " + b
			}
			f.Packages[a] = cut(b, 300)
		case "services":
			f.Services = append(f.Services, a)
		case "failed":
			f.Failed = append(f.Failed, a)
		case "ports":
			if i := strings.LastIndexByte(b, ':'); i >= 0 {
				host, port := b[:i], b[i+1:]
				if !strings.HasPrefix(host, "127.") && host != "[::1]" {
					ports[a+"/"+port] = true
				}
			}
		}
	}
	slices.Sort(f.Services)
	slices.Sort(f.Failed)
	f.Ports = slices.Sorted(maps.Keys(ports))
	return f
}

// Difference is one thing that is not as before.
type Difference struct {
	Kind   string `json:"kind"` // system, kernel, package, service, failed, port
	Name   string `json:"name"`
	Before string `json:"before,omitempty"`
	After  string `json:"after,omitempty"`
	// Bad marks what deserves a look: a service or port that is gone, a unit that fails now.
	Bad bool `json:"bad,omitempty"`
}

func compare(a, b Facts) []Difference {
	out := []Difference{}
	one := func(kind, x, y string) {
		if x != y {
			out = append(out, Difference{Kind: kind, Name: kind, Before: x, After: y})
		}
	}
	one("system", a.System, b.System)
	one("kernel", a.Kernel, b.Kernel)
	sets := func(kind string, x, y []string, goneBad, newBad bool) {
		for _, s := range x {
			if !slices.Contains(y, s) {
				out = append(out, Difference{Kind: kind, Name: s, Before: "yes", Bad: goneBad})
			}
		}
		for _, s := range y {
			if !slices.Contains(x, s) {
				out = append(out, Difference{Kind: kind, Name: s, After: "yes", Bad: newBad})
			}
		}
	}
	sets("failed", a.Failed, b.Failed, false, true)
	sets("service", a.Services, b.Services, true, false)
	sets("port", a.Ports, b.Ports, true, false)
	names := map[string]bool{}
	for n := range a.Packages {
		names[n] = true
	}
	for n := range b.Packages {
		names[n] = true
	}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		if x, y := a.Packages[n], b.Packages[n]; x != y {
			out = append(out, Difference{Kind: "package", Name: n, Before: x, After: y})
		}
	}
	slices.SortStableFunc(out, func(x, y Difference) int {
		if x.Bad == y.Bad {
			return 0
		}
		return cmp.Compare(btoi(y.Bad), btoi(x.Bad))
	})
	return out
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
