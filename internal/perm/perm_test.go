package perm

import (
	"slices"
	"testing"
)

func TestTidy(t *testing.T) {
	r, err := Rule{Object: Object{Kind: Machine, ID: " AB-C "}, Relations: []string{Delete, Console, Console}}.Tidy()
	if err != nil || r.Object.ID != "ab-c" || !slices.Equal(r.Relations, []string{View, Console, Delete}) {
		t.Errorf("%+v %v", r, err)
	}
	if r, _ := (Rule{Object: Object{Kind: Machine, ID: "a"}, Relations: []string{Console}}).Tidy(); slices.Contains(r.Relations, View) {
		t.Error("the console alone lets nobody see the machine's settings")
	}
	for name, bad := range map[string]Rule{
		"kind":     {Object: Object{Kind: "host", ID: "a"}, Relations: []string{View}},
		"no ID":    {Object: Object{Kind: Machine}, Relations: []string{View}},
		"path":     {Object: Object{Kind: Pool, ID: "a/b"}, Relations: []string{View}},
		"none":     {Object: Object{Kind: Machine, ID: "a"}},
		"no such":  {Object: Object{Kind: Machine, ID: "a"}, Relations: []string{"can_fly"}},
		"not here": {Object: Object{Kind: Pool, ID: "a"}, Relations: []string{Console}},
	} {
		if _, err := bad.Tidy(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, s := range []Subject{{}, {Kind: "user"}, {Kind: "robot", Name: "x"}} {
		if _, err := (Grant{Subject: s, Rule: Rule{Object: Object{Kind: Cluster}, Relations: []string{View}}}).Tidy(); err == nil {
			t.Errorf("%+v accepted", s)
		}
	}
}

func TestOn(t *testing.T) {
	grant := func(kind, name, object, id string, rel ...string) Grant {
		return Grant{Subject: Subject{kind, name}, Rule: Rule{Object: Object{Kind: object, ID: id}, Relations: rel}}
	}
	all := []Grant{
		grant("user", "ayse", Machine, "m1", Console), grant("group", "ops", Project, "web", View, Operate),
		grant("user", "root", Cluster, "", View, Operate, Edit), grant("user", "ops", Machine, "m9", Delete),
	}
	on := func(user string, groups []string, o Object, project string) []string {
		return On(For(all, user, groups), o, project)
	}
	for name, c := range map[string]struct{ got, want []string }{
		"one machine":               {on("ayse", nil, Object{Kind: Machine, ID: "M1"}, ""), []string{Console}},
		"another":                   {on("ayse", nil, Object{Kind: Machine, ID: "m2"}, ""), []string{}},
		"through the project":       {on("bob", []string{"ops"}, Object{Kind: Machine, ID: "m2"}, "web"), []string{View, Operate}},
		"another project":           {on("bob", []string{"ops"}, Object{Kind: Machine, ID: "m2"}, "db"), []string{}},
		"no project":                {on("bob", []string{"ops"}, Object{Kind: Machine, ID: "m2"}, ""), []string{}},
		"a pool of the same name":   {on("bob", []string{"ops"}, Object{Kind: Pool, ID: "web"}, "web"), []string{}},
		"the cluster":               {on("root", nil, Object{Kind: Pool, ID: "p"}, ""), []string{View, Edit}},
		"a user is not a group":     {on("x", []string{"ayse"}, Object{Kind: Machine, ID: "m1"}, ""), []string{}},
		"a group is not a username": {on("y", []string{"ops"}, Object{Kind: Machine, ID: "m9"}, ""), []string{}},
	} {
		if !slices.Equal(c.got, c.want) {
			t.Errorf("%s: %v, want %v", name, c.got, c.want)
		}
	}
}
