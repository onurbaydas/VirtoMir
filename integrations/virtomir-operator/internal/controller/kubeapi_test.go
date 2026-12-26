package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	v1 "github.com/onurbaydas/virtomir/integrations/virtomir-operator/api/v1alpha1"
)

// kubeAPI answers GET, PUT and DELETE of single namespaced objects like a Kubernetes API
// server: resource versions, the status subresource, generations and finalizers. The tests
// talk to it with the real client; controller-runtime's fake one is tied to the internals of
// one client-go minor version and stops compiling with the next.
type kubeAPI struct {
	mu   sync.Mutex
	objs map[string]*unstructured.Unstructured // by URL path
	rv   int
}

// put stores an object under a new resource version.
func (k *kubeAPI) put(path string, o *unstructured.Unstructured) {
	k.rv++
	o.SetResourceVersion(strconv.Itoa(k.rv))
	k.objs[path] = o
}

func (k *kubeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	k.mu.Lock()
	defer k.mu.Unlock()
	reply := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	fail := func(err *apierrors.StatusError) {
		s := err.Status()
		s.TypeMeta = metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}
		reply(int(s.Code), s)
	}
	path, status := strings.CutSuffix(r.URL.Path, "/status")
	parts := strings.Split(path, "/") // "", apis, group, version, namespaces, namespace, resource, name
	if len(parts) != 8 {
		fail(apierrors.NewBadRequest("unexpected path " + r.URL.Path))
		return
	}
	gr := schema.GroupResource{Group: parts[2], Resource: parts[6]}
	old, ok := k.objs[path]
	if !ok {
		fail(apierrors.NewNotFound(gr, parts[7]))
		return
	}
	switch {
	case r.Method == http.MethodGet:
		reply(http.StatusOK, old)
	case r.Method == http.MethodPut:
		in := &unstructured.Unstructured{}
		if err := json.NewDecoder(r.Body).Decode(in); err != nil {
			fail(apierrors.NewBadRequest(err.Error()))
			return
		}
		if rv := in.GetResourceVersion(); rv != "" && rv != old.GetResourceVersion() {
			fail(apierrors.NewConflict(gr, parts[7], nil))
			return
		}
		out := old.DeepCopy()
		if status {
			out.Object["status"] = in.Object["status"]
		} else {
			// Status, generation and deletion time are the server's.
			out.Object["spec"] = in.Object["spec"]
			out.SetFinalizers(in.GetFinalizers())
			out.SetLabels(in.GetLabels())
			out.SetAnnotations(in.GetAnnotations())
			if !reflect.DeepEqual(old.Object["spec"], out.Object["spec"]) {
				out.SetGeneration(old.GetGeneration() + 1)
			}
		}
		k.put(path, out)
		if out.GetDeletionTimestamp() != nil && len(out.GetFinalizers()) == 0 {
			delete(k.objs, path)
		}
		reply(http.StatusOK, out)
	case r.Method == http.MethodDelete && !status:
		if len(old.GetFinalizers()) == 0 {
			delete(k.objs, path)
		} else if old.GetDeletionTimestamp() == nil {
			out := old.DeepCopy()
			now := metav1.NewTime(time.Now())
			out.SetDeletionTimestamp(&now)
			k.put(path, out)
		}
		reply(http.StatusOK, metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusSuccess})
	default:
		fail(apierrors.NewMethodNotSupported(gr, r.Method))
	}
}

// newKube serves objs and returns a real client for them.
func newKube(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	k := &kubeAPI{objs: map[string]*unstructured.Unstructured{}}
	for _, obj := range objs {
		gvk, err := apiutil.GVKForObject(obj, s)
		if err != nil {
			t.Fatal(err)
		}
		mapper.Add(gvk, meta.RESTScopeNamespace)
		m, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			t.Fatal(err)
		}
		// Through JSON, so that a stored object looks like one that was sent.
		raw, err := json.Marshal(obj)
		if err != nil {
			t.Fatal(err)
		}
		content := map[string]any{}
		if err := json.Unmarshal(raw, &content); err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: content}
		u.SetGroupVersionKind(gvk)
		u.SetGeneration(1)
		k.put("/apis/"+gvk.Group+"/"+gvk.Version+"/namespaces/"+obj.GetNamespace()+"/"+m.Resource.Resource+"/"+obj.GetName(), u)
	}
	srv := httptest.NewServer(k)
	t.Cleanup(srv.Close)
	c, err := client.New(&rest.Config{Host: srv.URL, QPS: -1}, client.Options{Scheme: s, Mapper: mapper})
	if err != nil {
		t.Fatal(err)
	}
	return c
}
