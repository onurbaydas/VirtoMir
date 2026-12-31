package admin

import (
	"context"
	"encoding/json"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Project is a Compose project: containers described together in one file.
type Project struct {
	Name   string `json:"name"`
	Engine string `json:"engine"`
	File   string `json:"file"`
	Status string `json:"status"` // running(3), exited(1)
	// Ours: made here, in composeDir.
	Ours bool `json:"ours"`
}

const composeDir = "/opt/compose"

// composeScript finds Compose: docker's plugin, the older program, or Podman's.
const composeScript = `comp() { if docker compose version >/dev/null 2>&1; then docker compose "$@"; elif command -v docker-compose >/dev/null 2>&1 && docker info >/dev/null 2>&1; then docker-compose "$@"; elif command -v podman-compose >/dev/null 2>&1; then podman-compose "$@"; elif podman compose version >/dev/null 2>&1; then podman compose "$@"; else echo "Compose is not installed on this server." >&2; return 127; fi; }
haveco() { docker compose version >/dev/null 2>&1 || command -v docker-compose >/dev/null 2>&1 || command -v podman-compose >/dev/null 2>&1 || podman compose version >/dev/null 2>&1; }
`

// Projects lists them, those that are down too when they were made here. ok says whether
// Compose is there.
func Projects(ctx context.Context, h Host) (list []Project, ok bool, err error) {
	out, err := sh(ctx, h, composeScript+`echo @@have; haveco && echo yes
echo @@labels; for e in docker podman; do command -v $e >/dev/null 2>&1 || continue; $e ps -a --format '{{.Label "com.docker.compose.project"}}|{{.Label "com.docker.compose.project.config_files"}}|{{.Label "com.docker.compose.project.working_dir"}}|{{.State}}' 2>/dev/null | sed "s/^/$e|/"; done
echo @@podman; command -v podman >/dev/null 2>&1 && podman ps -a --format json 2>/dev/null | head -c 1000000; echo
echo @@files; ls `+composeDir+`/*/compose.yaml 2>/dev/null; true`)
	if err != nil {
		return nil, false, err
	}
	s := sections(out)
	type key struct{ engine, name string }
	seen := map[key]*Project{}
	states := map[key]map[string]int{}
	add := func(engine, name, files, dir, state string) {
		if name == "" {
			return
		}
		k := key{engine, name}
		if seen[k] == nil {
			f, _, _ := strings.Cut(files, ",")
			if f != "" && !strings.HasPrefix(f, "/") {
				f = path.Join(dir, f)
			}
			seen[k], states[k] = &Project{Name: name, Engine: engine, File: f}, map[string]int{}
		}
		states[k][strings.ToLower(state)]++
	}
	for _, l := range lines(s["labels"]) {
		if f := strings.Split(l, "|"); len(f) == 5 {
			add(f[0], f[1], f[2], f[3], f[4])
		}
	}
	var pods []struct {
		State  string
		Labels map[string]string
	}
	_ = json.Unmarshal([]byte(s["podman"]), &pods)
	for _, p := range pods {
		if n := p.Labels["io.podman.compose.project"]; n != "" && p.Labels["com.docker.compose.project"] == "" {
			add("podman", n, p.Labels["com.docker.compose.project.config_files"], p.Labels["com.docker.compose.project.working_dir"], p.State)
		}
	}
	list = []Project{}
	for k, p := range seen {
		parts := []string{}
		for st, n := range states[k] {
			parts = append(parts, st+"("+strconv.Itoa(n)+")")
		}
		slices.Sort(parts)
		p.Status = strings.Join(parts, ", ")
		list = append(list, *p)
	}
	for _, f := range lines(s["files"]) {
		n := path.Base(path.Dir(f))
		if i := slices.IndexFunc(list, func(p Project) bool { return p.File == f || p.Name == n }); i >= 0 {
			list[i].Ours, list[i].File = true, f
		} else {
			list = append(list, Project{Name: n, File: f, Ours: true})
		}
	}
	slices.SortFunc(list, func(a, b Project) int { return strings.Compare(a.Name, b.Name) })
	return list, strings.TrimSpace(s["have"]) != "", nil
}

var projectRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,60}$`)

// NewProject writes the file of a project; Compose looks it over before it counts.
func NewProject(ctx context.Context, h Host, name, text string) error {
	if !projectRE.MatchString(name) {
		return invalidf("the name takes small letters, digits and dashes")
	}
	if strings.TrimSpace(text) == "" || len(text) > MaxText {
		return invalidf("write the Compose file")
	}
	_, err := run(ctx, h, []byte(text), composeScript+`d=`+composeDir+`/$1; [ ! -e "$d/compose.yaml" ] || { echo "There is a project $1 already." >&2; exit 1; }
new=; [ -d "$d" ] || new=1; mkdir -p "$d"; cat >"$d/compose.yaml"; cd "$d" && why=$(comp -f compose.yaml config 2>&1 >/dev/null) || { rm -f "$d/compose.yaml"; [ -z "$new" ] || rmdir "$d"; echo "Compose does not take it:" >&2; echo "$why" | tail -4 >&2; exit 1; }`, name)
	return err
}

// ProjectJob runs up, update (newer images, then up), stop, restart or down, telling w. The
// volumes stay.
func ProjectJob(ctx context.Context, h Host, p Project, action string, w io.Writer) error {
	if err := checkPath(p.File); err != nil {
		return err
	}
	if !projectRE.MatchString(p.Name) {
		return invalidf("%q is not a project", p.Name)
	}
	do := map[string]string{"up": `c up -d`, "update": `c pull && c up -d`, "stop": `c stop`, "restart": `c restart`, "down": `c down`,
		"delete": `c down && { case $1 in ` + composeDir + `/*/compose.yaml) v=` + versionsDir + `$1; umask 077; mkdir -p "$v"; mv "$1" "$v/$(date +%Y%m%dT%H%M%S)"; rmdir "$(dirname "$1")" 2>/dev/null ;; esac; true; }`}[action]
	if do == "" {
		return invalidf("a project does not know %q", action)
	}
	return stream(ctx, h, composeScript+`[ -f "$1" ] || { echo "$1 is not on the server." >&2; exit 44; }; cd "$(dirname "$1")" || exit 1; n=$2; c() { comp -p "$n" -f "$F" "$@" 2>&1; }; F=$1
`+do, w, p.File, p.Name)
}

// NewerImages says for which of the images in use their registry has another build now.
func NewerImages(ctx context.Context, h Host) ([]string, error) {
	// skopeo and docker's own client can ask without downloading; the rest cannot.
	out, err := sh(ctx, h, `have() { command -v "$1" >/dev/null 2>&1; }
for e in docker podman; do have $e || continue; $e ps --format '{{.Image}}' 2>/dev/null; done | sort -u | grep -vE '^(sha256:|[0-9a-f]{12,64}$|localhost/)' | grep -v '@' | head -40 | while IFS= read -r i; do
l=; for e in docker podman; do have $e && l="$l $($e image inspect --format '{{join .RepoDigests " "}}' "$i" 2>/dev/null)"; done; [ -n "$(echo $l)" ] || continue
r=; if have skopeo; then n=$i; case $i in */*) case ${i%%/*} in *.*|*:*) n=$i ;; *) n=docker.io/$i ;; esac ;; *) n=docker.io/library/$i ;; esac; r=$(timeout 15 skopeo inspect --no-tags --raw "docker://$n" 2>/dev/null | sha256sum | cut -d' ' -f1); [ "$r" != e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855 ] || r=
elif have docker && docker buildx version >/dev/null 2>&1; then r=$(timeout 15 docker buildx imagetools inspect --format '{{json .Manifest}}' "$i" 2>/dev/null | tr -d ' \n\t' | sed -n 's/^{[^[{]*"digest":"sha256:\([0-9a-f]*\)".*/\1/p'); fi
[ -z "$r" ] || case $l in *"$r"*) ;; *) echo "$i" ;; esac; done; true`)
	if err != nil {
		return nil, err
	}
	return lines(string(out)), nil
}
