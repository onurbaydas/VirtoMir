package away

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/onurbaydas/virtomir/internal/engines"
	"github.com/onurbaydas/virtomir/internal/imports"
)

// App is a container a cloud runs without a machine of one's own: a Cloud Run or ECS service.
type App struct {
	ID      string `json:"id"`
	Account string `json:"account"`
	Kind    string `json:"kind"` // run, ecs
	Name    string `json:"name"`
	Region  string `json:"region"`
	// Cluster of an ECS service.
	Cluster    string        `json:"cluster,omitempty"`
	Containers []ContainerOf `json:"containers"`
	URL        string        `json:"url,omitempty"`
	// State: ready, changing or failed; Why says more.
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
	// Min and Max copies of Cloud Run (0: the cloud's own limit); ECS runs Want of them.
	Min     int `json:"min"`
	Max     int `json:"max"`
	Want    int `json:"want"`
	Running int `json:"running"`
	// Daemon: one on every machine, nothing to choose.
	Daemon bool `json:"daemon,omitempty"`

	task string // ECS: the task definition
}

const (
	runURL    = "https://run.googleapis.com"
	ecsTarget = "AmazonEC2ContainerServiceV20141113."
)

// Apps of the cloud accounts; errs are by account.
func (s *Service) Apps(ctx context.Context, fresh bool) ([]App, map[string]string) {
	return collect(ctx, s, &s.services, fresh, []string{imports.AWS, imports.Google}, func(ctx context.Context, cs *imports.CloudSession, a imports.Cloud) ([]App, error) {
		if a.Kind == imports.Google {
			return runApps(ctx, cs, a)
		}
		return inRegions(ctx, cs, a.Region, func(region string) ([]App, error) { return ecsApps(ctx, cs, a, region) })
	}, func(a, b App) int { return cmp.Compare(strings.ToLower(a.Name)+a.ID, strings.ToLower(b.Name)+b.ID) })
}

func runApps(ctx context.Context, cs *imports.CloudSession, a imports.Cloud) ([]App, error) {
	var out []App
	for next := ""; ; {
		// The older version of the API lists all regions at once.
		var list struct {
			Metadata struct{ Continue string }
			Items    []struct {
				Metadata struct {
					Name   string
					Labels map[string]string
				}
				Spec struct {
					Template struct {
						Metadata struct{ Annotations map[string]string }
						Spec     podSpec
					}
				}
				Status struct {
					URL        string
					Conditions []struct{ Type, Status, Message string }
				}
			}
		}
		q := url.Values{"limit": {"200"}}
		if next != "" {
			q.Set("continue", next)
		}
		if _, err := cs.JSON(ctx, http.MethodGet, runURL+"/apis/serving.knative.dev/v1/namespaces/"+url.PathEscape(cs.Project())+"/services?"+q.Encode(), nil, &list); err != nil {
			return out, err
		}
		for _, i := range list.Items {
			region := i.Metadata.Labels["cloud.googleapis.com/location"]
			x := App{ID: idOf(a.Name, "run", region, i.Metadata.Name), Account: a.Name, Kind: "run", Name: i.Metadata.Name, Region: region, URL: i.Status.URL, State: "changing", Containers: i.Spec.Template.Spec.containers()}
			x.Min, _ = strconv.Atoi(i.Spec.Template.Metadata.Annotations["autoscaling.knative.dev/minScale"])
			x.Max, _ = strconv.Atoi(i.Spec.Template.Metadata.Annotations["autoscaling.knative.dev/maxScale"])
			for _, c := range i.Status.Conditions {
				if c.Type == "Ready" {
					x.State = map[string]string{"True": "ready", "False": "failed"}[c.Status]
					if x.State == "" {
						x.State = "changing"
					}
					if x.State != "ready" {
						x.Why = c.Message
					}
				}
			}
			out = append(out, x)
		}
		if next = list.Metadata.Continue; next == "" {
			return out, nil
		}
	}
}

// taskKeys are what a task definition is made from; AWS answers more than it takes.
var taskKeys = []string{"family", "taskRoleArn", "executionRoleArn", "networkMode", "containerDefinitions", "volumes", "placementConstraints", "requiresCompatibilities", "cpu", "memory", "pidMode", "ipcMode", "proxyConfiguration", "inferenceAccelerators", "ephemeralStorage", "runtimePlatform", "enableFaultInjection", "trustedExecutionConfiguration"}

func ecsCall(ctx context.Context, cs *imports.CloudSession, region, action string, in, into any) error {
	return cs.AWS(ctx, region, "ecs", http.MethodPost, "/", ecsTarget+action, in, into)
}

func ecsApps(ctx context.Context, cs *imports.CloudSession, a imports.Cloud, region string) ([]App, error) {
	pages := func(action string, in map[string]any, arns func() ([]string, string), into any) ([]string, error) {
		var all []string
		in = maps.Clone(in)
		for {
			if err := ecsCall(ctx, cs, region, action, in, into); err != nil {
				return all, err
			}
			part, next := arns()
			all = append(all, part...)
			if next == "" {
				return all, nil
			}
			in["nextToken"] = next
		}
	}
	var c struct {
		ClusterArns []string
		NextToken   string
	}
	clusters, err := pages("ListClusters", map[string]any{}, func() ([]string, string) {
		l, n := c.ClusterArns, c.NextToken
		c.ClusterArns, c.NextToken = nil, ""
		return l, n
	}, &c)
	if err != nil {
		return nil, err
	}
	var out []App
	images := map[string][]ContainerOf{}
	for _, cluster := range clusters {
		var l struct {
			ServiceArns []string
			NextToken   string
		}
		arns, err := pages("ListServices", map[string]any{"cluster": cluster, "maxResults": 100}, func() ([]string, string) {
			x, n := l.ServiceArns, l.NextToken
			l.ServiceArns, l.NextToken = nil, ""
			return x, n
		}, &l)
		if err != nil {
			return out, err
		}
		for part := range slices.Chunk(arns, 10) {
			var d struct {
				Services []struct {
					ServiceName, Status, TaskDefinition, SchedulingStrategy string
					DesiredCount, RunningCount                              int
					Deployments                                             []struct{ Status, RolloutState, RolloutStateReason string }
					Events                                                  []struct{ Message string }
				}
			}
			if err := ecsCall(ctx, cs, region, "DescribeServices", map[string]any{"cluster": cluster, "services": part}, &d); err != nil {
				return out, err
			}
			for _, v := range d.Services {
				if v.Status == "INACTIVE" {
					continue
				}
				name := cluster[strings.LastIndex(cluster, "/")+1:]
				x := App{ID: idOf(a.Name, "ecs", region, name, v.ServiceName), Account: a.Name, Kind: "ecs", Name: v.ServiceName, Region: region, Cluster: name, State: "ready", Want: v.DesiredCount, Running: v.RunningCount,
					Daemon: v.SchedulingStrategy == "DAEMON", task: v.TaskDefinition}
				if v.RunningCount != v.DesiredCount || v.Status == "DRAINING" {
					x.State = "changing"
					if len(v.Events) > 0 {
						x.Why = v.Events[0].Message
					}
				}
				for _, y := range v.Deployments {
					if y.Status == "PRIMARY" && y.RolloutState == "FAILED" {
						x.State, x.Why = "failed", y.RolloutStateReason
					}
				}
				if _, known := images[v.TaskDefinition]; !known && v.TaskDefinition != "" {
					var t struct {
						TaskDefinition struct {
							ContainerDefinitions []struct{ Name, Image string }
						}
					}
					if err := ecsCall(ctx, cs, region, "DescribeTaskDefinition", map[string]any{"taskDefinition": v.TaskDefinition}, &t); err != nil {
						return out, err
					}
					images[v.TaskDefinition] = podSpec{Containers: t.TaskDefinition.ContainerDefinitions}.containers()
				}
				if x.Containers = images[v.TaskDefinition]; x.Containers == nil {
					x.Containers = []ContainerOf{}
				}
				out = append(out, x)
			}
		}
	}
	return out, nil
}

// app finds one and signs in to its account.
func (s *Service) app(ctx context.Context, id string) (App, *imports.CloudSession, error) {
	all, _ := s.Apps(ctx, false)
	i := slices.IndexFunc(all, func(a App) bool { return a.ID == id })
	if i < 0 {
		return App{}, nil, missingf("there is no such service")
	}
	cs, err := s.session(all[i].Account)
	return all[i], cs, err
}

func (s *Service) session(account string) (*imports.CloudSession, error) {
	a, ok := s.accounts.Get(account)
	if !ok {
		return nil, missingf("there is no cloud account called %s", account)
	}
	return imports.DialCloud(a, s.Transport)
}

// AppName for the activity log.
func (s *Service) AppName(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range s.services.items {
		if a.ID == id {
			return a.Name
		}
	}
	return id
}

// stale makes the next look ask the clouds.
func (s *Service) stale() {
	s.mu.Lock()
	s.services.at = time.Time{}
	s.mu.Unlock()
}

// AppChange: what is nil or empty stays.
type AppChange struct {
	Min       *int   `json:"min,omitempty"`
	Max       *int   `json:"max,omitempty"`
	Want      *int   `json:"want,omitempty"`
	Image     string `json:"image,omitempty"`
	Container string `json:"container,omitempty"`
	// Again: new copies of what runs already.
	Again bool `json:"again,omitempty"`
}

func (a App) path(cs *imports.CloudSession) string {
	return "/v2/projects/" + url.PathEscape(cs.Project()) + "/locations/" + url.PathEscape(a.Region) + "/services/" + url.PathEscape(a.Name)
}

func count(n *int, least, most int) error {
	if n != nil && (*n < least || *n > most) {
		return invalidf("between %d and %d copies", least, most)
	}
	return nil
}

// ChangeApp changes how many copies run, or their image.
func (s *Service) ChangeApp(ctx context.Context, id string, c AppChange) error {
	if c.Image != "" {
		if _, err := engines.NormalizeRef(c.Image); err != nil {
			return err
		}
	}
	a, cs, err := s.app(ctx, id)
	if err != nil {
		return err
	}
	defer cs.Close()
	defer s.stale()
	if a.Kind == "ecs" {
		return changeECS(ctx, cs, a, c)
	}
	if err := cmp.Or(count(c.Min, 0, mostReplicas), count(c.Max, 1, mostReplicas)); err != nil {
		return err
	}
	if c.Want != nil {
		return invalidf("Cloud Run starts copies as they are needed: choose the least and the most")
	}
	if c.Min == nil && c.Max == nil && c.Image == "" && !c.Again {
		return invalidf("nothing to change")
	}
	var now map[string]any
	if _, err := cs.JSON(ctx, http.MethodGet, runURL+a.path(cs), nil, &now); err != nil {
		return err
	}
	t, _ := now["template"].(map[string]any)
	if t == nil {
		return imports.Sourcef("Google gave a service without a template.")
	}
	delete(t, "revision") // the next one needs a name of its own
	if c.Min != nil || c.Max != nil {
		sc, _ := t["scaling"].(map[string]any)
		if sc == nil {
			sc = map[string]any{}
		}
		if c.Min != nil {
			sc["minInstanceCount"] = *c.Min
		}
		if c.Max != nil {
			sc["maxInstanceCount"] = *c.Max
		}
		least, most := number(sc["minInstanceCount"]), number(sc["maxInstanceCount"])
		if most != 0 && least > most {
			return invalidf("the least cannot be more than the most")
		}
		t["scaling"] = sc
	}
	if c.Image != "" {
		list, _ := t["containers"].([]any)
		if err := newImage(list, c.Container, c.Image); err != nil {
			return err
		}
	}
	q := "?updateMask=template"
	if c.Again {
		q += "&forceNewRevision=true"
	}
	// The etag makes Google refuse when somebody changed it in between.
	_, err = cs.JSON(ctx, http.MethodPatch, runURL+a.path(cs)+q, map[string]any{"template": t, "etag": now["etag"]}, nil)
	return err
}

func number(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

func newImage(list []any, name, image string) error {
	for _, x := range list {
		m, _ := x.(map[string]any)
		if n, _ := m["name"].(string); m != nil && (name != "" && n == name || name == "" && len(list) == 1) {
			m["image"] = image
			return nil
		}
	}
	return invalidf("choose which container gets the new image")
}

func changeECS(ctx context.Context, cs *imports.CloudSession, a App, c AppChange) error {
	if c.Min != nil || c.Max != nil {
		return invalidf("an ECS service runs a fixed number of copies")
	}
	if err := count(c.Want, 0, mostReplicas); err != nil {
		return err
	}
	in := map[string]any{"cluster": a.Cluster, "service": a.Name}
	if c.Want != nil {
		if a.Daemon {
			return invalidf("this service runs once on every machine")
		}
		in["desiredCount"] = *c.Want
	}
	if c.Image != "" {
		var got struct{ TaskDefinition map[string]any }
		if err := ecsCall(ctx, cs, a.Region, "DescribeTaskDefinition", map[string]any{"taskDefinition": a.task}, &got); err != nil {
			return err
		}
		next := map[string]any{}
		for _, k := range taskKeys {
			if v, ok := got.TaskDefinition[k]; ok && v != nil {
				next[k] = v
			}
		}
		list, _ := next["containerDefinitions"].([]any)
		if err := newImage(list, c.Container, c.Image); err != nil {
			return err
		}
		var made struct {
			TaskDefinition struct{ TaskDefinitionArn string }
		}
		if err := ecsCall(ctx, cs, a.Region, "RegisterTaskDefinition", next, &made); err != nil {
			return err
		}
		in["taskDefinition"] = made.TaskDefinition.TaskDefinitionArn
	}
	if c.Again {
		in["forceNewDeployment"] = true
	}
	if len(in) == 2 {
		return invalidf("nothing to change")
	}
	return ecsCall(ctx, cs, a.Region, "UpdateService", in, nil)
}

// DeleteApp ends a service for good.
func (s *Service) DeleteApp(ctx context.Context, id string) error {
	a, cs, err := s.app(ctx, id)
	if err != nil {
		return err
	}
	defer cs.Close()
	defer s.stale()
	if a.Kind == "ecs" {
		return ecsCall(ctx, cs, a.Region, "DeleteService", map[string]any{"cluster": a.Cluster, "service": a.Name, "force": true}, nil)
	}
	_, err = cs.JSON(ctx, http.MethodDelete, runURL+a.path(cs), nil, nil)
	return err
}

// NewApp is a new Cloud Run service. An ECS one needs roles, networks and a cluster that AWS
// has to be told about; those that exist are changed from here.
type NewApp struct {
	Account string   `json:"account"`
	Region  string   `json:"region"`
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	Port    int      `json:"port"`
	Env     []string `json:"env"`
	Max     int      `json:"max"`
	// Public: everybody may call it, not only who Google knows.
	Public bool `json:"public"`
}

var (
	runName   = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,47}[a-z0-9])?$`)
	runRegion = regexp.MustCompile(`^[a-z]+-[a-z]+[0-9]+$`)
)

// CreateApp makes a service on Cloud Run.
func (s *Service) CreateApp(ctx context.Context, n NewApp) error {
	a, ok := s.accounts.Get(n.Account)
	switch {
	case !ok || a.Kind != imports.Google:
		return invalidf("choose a Google Cloud account")
	case !runName.MatchString(n.Name):
		return invalidf("the name starts with a letter and takes up to 49 small letters, digits and dashes")
	case !runRegion.MatchString(n.Region):
		return invalidf("choose a region, like europe-west3")
	case n.Port < 1 || n.Port > 65535:
		return invalidf("say which port the application listens on")
	case n.Max < 1 || n.Max > mostReplicas:
		return invalidf("between 1 and %d copies at most", mostReplicas)
	}
	if _, err := engines.NormalizeRef(n.Image); err != nil {
		return err
	}
	env := []map[string]string{}
	for _, e := range n.Env {
		k, v, ok := strings.Cut(e, "=")
		if !ok || !envName.MatchString(k) {
			return invalidf("%q is not a variable like NAME=value", k)
		}
		env = append(env, map[string]string{"name": k, "value": v})
	}
	cs, err := s.session(n.Account)
	if err != nil {
		return err
	}
	defer cs.Close()
	defer s.stale()
	_, err = cs.JSON(ctx, http.MethodPost, runURL+"/v2/projects/"+url.PathEscape(cs.Project())+"/locations/"+n.Region+"/services?serviceId="+n.Name, map[string]any{
		"invokerIamDisabled": n.Public,
		"labels":             map[string]string{"managed-by": "virtomir"},
		"template": map[string]any{"scaling": map[string]int{"maxInstanceCount": n.Max}, "containers": []any{
			map[string]any{"image": n.Image, "ports": []any{map[string]int{"containerPort": n.Port}}, "env": env}}},
	}, nil)
	return err
}

// Accounts that can have services, for the form.
func (s *Service) AppAccounts() []string {
	out := []string{}
	for _, a := range s.accounts.List() {
		if a.Kind == imports.Google {
			out = append(out, a.Name)
		}
	}
	return out
}
