package away

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/onurbaydas/virtomir/internal/hypervisors"
	"github.com/onurbaydas/virtomir/internal/imports"
)

const (
	lookEvery = 2 * time.Minute
	// A sign-in to EKS is good for 15 minutes, the others for an hour.
	kubeFor = 10 * time.Minute
)

// cloudCluster is a managed cluster, and what is needed to sign in to it.
type cloudCluster struct {
	PlaceInfo
	server, ca string
	path       string // Azure: the resource
}

var clusterNames = map[string]string{imports.AWS: "EKS", imports.Google: "GKE", imports.Azure: "AKS"}

// Clusters found in the cloud accounts; errs are by account. fresh asks again now.
func (s *Service) Clusters(ctx context.Context, fresh bool) ([]PlaceInfo, map[string]string) {
	all, errs := s.clusters(ctx, fresh)
	out := make([]PlaceInfo, len(all))
	for i, c := range all {
		out[i] = c.PlaceInfo
	}
	return out, errs
}

func (s *Service) clusters(ctx context.Context, fresh bool) ([]cloudCluster, map[string]string) {
	return collect(ctx, s, &s.found, fresh, []string{imports.AWS, imports.Google, imports.Azure}, clustersOf,
		func(a, b cloudCluster) int { return cmp.Compare(a.Name+a.ID, b.Name+b.ID) })
}

// collect asks every account of these kinds at once and keeps the answer for a while.
func collect[T any](ctx context.Context, s *Service, c *cache[T], fresh bool, kinds []string, ask func(context.Context, *imports.CloudSession, imports.Cloud) ([]T, error), order func(a, b T) int) ([]T, map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s.mu.Lock()
	items, errs, at := c.items, c.errs, c.at
	s.mu.Unlock()
	if !fresh && time.Since(at) < lookEvery {
		return items, errs
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	items, errs = []T{}, map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, a := range s.accounts.List() {
		if !slices.Contains(kinds, a.Kind) {
			continue
		}
		wg.Go(func() {
			part, err := func() ([]T, error) {
				full, ok := s.accounts.Get(a.Name)
				if !ok {
					return nil, nil
				}
				cs, err := imports.DialCloud(full, s.Transport)
				if err != nil {
					return nil, err
				}
				defer cs.Close()
				return ask(ctx, cs, full)
			}()
			mu.Lock()
			defer mu.Unlock()
			items = append(items, part...) // some regions may have answered
			if err != nil {
				errs[a.Name] = err.Error()
			}
		})
	}
	wg.Wait()
	slices.SortFunc(items, order)
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx.Err() == nil {
		c.at = time.Now()
	}
	c.items, c.errs = items, errs
	return items, errs
}

func idOf(parts ...string) string {
	h := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "cloud-" + hex.EncodeToString(h[:8])
}

// inRegions asks all regions of an AWS account at once. Regions that refuse (a policy of the
// organization may) are left out as long as one answers.
func inRegions[T any](ctx context.Context, cs *imports.CloudSession, home string, ask func(region string) ([]T, error)) ([]T, error) {
	var got struct {
		Names []string `xml:"regionInfo>item>regionName"`
	}
	if err := cs.EC2(ctx, "", "DescribeRegions", nil, &got); err != nil || len(got.Names) == 0 {
		got.Names = []string{home} // the account may not list them
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	var out []T
	var first error
	answered := false
	for _, r := range got.Names {
		wg.Go(func() {
			part, err := ask(r)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				answered = true
			} else if first == nil || r == home {
				first = err
			}
			out = append(out, part...)
		})
	}
	wg.Wait()
	if answered {
		first = nil
	}
	return out, first
}

func clustersOf(ctx context.Context, cs *imports.CloudSession, a imports.Cloud) ([]cloudCluster, error) {
	info := func(name, region, address, version, state string) PlaceInfo {
		return PlaceInfo{ID: idOf(a.Name, region, name), Name: name, Kind: Kubernetes, Address: address, Account: a.Name, Cloud: clusterNames[a.Kind], Region: region, Version: version, State: strings.ToLower(state)}
	}
	switch a.Kind {
	case imports.AWS:
		return inRegions(ctx, cs, a.Region, func(region string) ([]cloudCluster, error) {
			var out []cloudCluster
			for next := ""; ; {
				var list struct {
					Clusters  []string
					NextToken string
				}
				if err := cs.AWS(ctx, region, "eks", http.MethodGet, "/clusters"+pageQuery(next), "", nil, &list); err != nil {
					return out, err
				}
				for _, name := range list.Clusters {
					var d struct {
						Cluster struct {
							Endpoint, Version, Status string
							CertificateAuthority      struct{ Data string }
						}
					}
					if err := cs.AWS(ctx, region, "eks", http.MethodGet, "/clusters/"+url.PathEscape(name), "", nil, &d); err != nil {
						return out, err
					}
					out = append(out, cloudCluster{PlaceInfo: info(name, region, strings.TrimPrefix(d.Cluster.Endpoint, "https://"), d.Cluster.Version, d.Cluster.Status),
						server: d.Cluster.Endpoint, ca: d.Cluster.CertificateAuthority.Data})
				}
				if next = list.NextToken; next == "" {
					return out, nil
				}
			}
		})
	case imports.Google:
		var list struct {
			Clusters []struct {
				Name, Location, Endpoint, Status, CurrentMasterVersion string
				MasterAuth                                             struct{ ClusterCaCertificate string }
			}
		}
		if _, err := cs.JSON(ctx, http.MethodGet, "https://container.googleapis.com/v1/projects/"+url.PathEscape(cs.Project())+"/locations/-/clusters", nil, &list); err != nil {
			return nil, err
		}
		var out []cloudCluster
		for _, c := range list.Clusters {
			out = append(out, cloudCluster{PlaceInfo: info(c.Name, c.Location, c.Endpoint, c.CurrentMasterVersion, c.Status), server: "https://" + c.Endpoint, ca: c.MasterAuth.ClusterCaCertificate})
		}
		return out, nil
	}
	var out []cloudCluster
	at := azureURL + "/subscriptions/" + url.PathEscape(a.Project) + "/providers/Microsoft.ContainerService/managedClusters?api-version=" + aksVersion
	for at != "" {
		var list struct {
			Value []struct {
				ID, Name, Location string
				Properties         struct {
					Fqdn, PrivateFQDN, KubernetesVersion, ProvisioningState string
					PowerState                                              struct{ Code string }
				}
			}
			NextLink string
		}
		if _, err := cs.JSON(ctx, http.MethodGet, at, nil, &list); err != nil {
			return out, err
		}
		for _, c := range list.Value {
			state := c.Properties.ProvisioningState
			if c.Properties.PowerState.Code == "Stopped" {
				state = "stopped"
			}
			cl := cloudCluster{PlaceInfo: info(c.Name, c.Location, cmp.Or(c.Properties.Fqdn, c.Properties.PrivateFQDN), c.Properties.KubernetesVersion, state), path: c.ID}
			cl.ID = idOf(a.Name, strings.ToLower(c.ID)) // names repeat between resource groups
			out = append(out, cl)
		}
		if at = list.NextLink; at != "" && !strings.HasPrefix(at, azureURL+"/") {
			return out, imports.Sourcef("Azure gave a next page that is somewhere else.")
		}
	}
	return out, nil
}

func pageQuery(next string) string {
	if next == "" {
		return ""
	}
	return "?nextToken=" + url.QueryEscape(next)
}

const (
	azureURL   = "https://management.azure.com"
	aksVersion = "2024-05-01"
)

// Cluster signs in to a cluster: one that was added, or one of a cloud account.
func (s *Service) Cluster(ctx context.Context, id string) (*hypervisors.Kube, error) {
	s.mu.Lock()
	p, added := s.place(id)
	k, signedIn := s.kubes[id]
	s.mu.Unlock()
	if signedIn && time.Now().Before(k.until) {
		return k.k, nil
	}
	var kube *hypervisors.Kube
	var err error
	if added {
		if p.Kind != Kubernetes {
			return nil, missingf("there is no such cluster")
		}
		kube, err = hypervisors.ParseKube(p.Kubeconfig)
	} else {
		kube, err = s.cloudKube(ctx, id)
	}
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if added {
		if now, ok := s.place(id); !ok || now.Kubeconfig != p.Kubeconfig {
			return nil, refusedf("the sign-in of this cluster has just been changed; try again")
		}
	}
	s.kubes[id] = kubeAt{kube, time.Now().Add(kubeFor)}
	return kube, nil
}

func (s *Service) cloudKube(ctx context.Context, id string) (*hypervisors.Kube, error) {
	all, _ := s.clusters(ctx, false)
	i := slices.IndexFunc(all, func(c cloudCluster) bool { return c.ID == id })
	if i < 0 {
		return nil, missingf("there is no such cluster")
	}
	c := all[i]
	a, ok := s.accounts.Get(c.Account)
	if !ok {
		return nil, missingf("the cloud account of this cluster was removed")
	}
	cs, err := imports.DialCloud(a, s.Transport)
	if err != nil {
		return nil, err
	}
	defer cs.Close()
	switch a.Kind {
	case imports.AWS:
		return hypervisors.KubeAt(c.server, c.ca, cs.ClusterToken(c.Region, c.Name))
	case imports.Google:
		tok, err := cs.Token(ctx)
		if err != nil {
			return nil, err
		}
		return hypervisors.KubeAt(c.server, c.ca, tok)
	}
	// What a user gets may ask for a program to sign in with; what an admin gets does not.
	var last error
	for _, how := range []string{"listClusterUserCredential", "listClusterAdminCredential"} {
		var got struct{ Kubeconfigs []struct{ Value string } }
		if _, err := cs.JSON(ctx, http.MethodPost, azureURL+c.path+"/"+how+"?api-version="+aksVersion, nil, &got); err != nil {
			last = err
			continue
		}
		if len(got.Kubeconfigs) == 0 {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(got.Kubeconfigs[0].Value)
		if err != nil {
			last = imports.Sourcef("Azure gave a kubeconfig that cannot be read.")
			continue
		}
		k, err := hypervisors.ParseKube(string(raw))
		if err == nil {
			return k, nil
		}
		last = err
	}
	if last == nil {
		last = refusedf("Azure gave no sign-in to this cluster")
	}
	return nil, last
}

// signInHint says what is missing on the cloud's side when a cluster answers 401 or 403.
func (s *Service) signInHint(id string, err error) error {
	if !hypervisors.Unauthorized(err) {
		return err
	}
	s.mu.Lock()
	delete(s.kubes, id)
	cloud := ""
	for _, c := range s.found.items {
		if c.ID == id {
			cloud = c.Cloud
		}
	}
	s.mu.Unlock()
	if cloud == "EKS" {
		return refusedf("the cluster does not know this AWS account's user yet: give it an access entry with a policy in the EKS console (Access tab of the cluster)")
	}
	return kubeWhy(err)
}
