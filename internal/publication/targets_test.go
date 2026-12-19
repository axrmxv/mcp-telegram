package publication

import (
	"testing"
)

func TestTargetCatalog(t *testing.T) {
	c, err := ParseTargets(`[{"id":"channel:123456789","type":"channel","name":"News"},{"id":"channel:99","type":"supergroup","name":"Forum","topics":[5]},{"id":"chat:3","type":"group","name":"Team"}]`, "channel:123456789")
	if err != nil {
		t.Fatal(err)
	}
	if c.DefaultChatID() != "-1000123456789" || len(c.List()) != 3 || !c.List()[0].Default {
		t.Fatal(c.List())
	}
	c.List()[1].Topics[0] = 4
	for _, tc := range []struct {
		id    string
		topic int64
		want  string
	}{
		{"", 0, "-1000123456789"}, {"channel:99", 5, "-1000000000099"}, {"chat:3", 0, "-3"},
		{"channel:99", 4, ""}, {"chat:3", 5, ""}, {"channel:123456789", 5, ""}, {"channel:99", -5, ""},
		{"-3", 0, ""}, {"chat:4", 0, ""}, {"user:3", 0, ""},
	} {
		got, err := c.Resolve(tc.id, tc.topic)
		if got.ChatID != tc.want || (tc.want == "") != (err != nil) {
			t.Error(tc, got, err)
		}
		if err == nil {
			if again, e := c.Check(got.ChatID, tc.topic); e != nil || again != got {
				t.Error(again, e)
			}
		}
	}
	if _, err := c.Check("", 0); err == nil {
		t.Fatal("empty journal route fell back to default")
	}
}

func TestTargetValidation(t *testing.T) {
	for _, bad := range []string{
		`[]`, `null`, `[{}]`,
		`[{"id":"chat:1","type":"channel","name":"A"}]`,
		`[{"id":"user:1","type":"group","name":"A"}]`,
		`[{"id":"chat:01","type":"group","name":"A"}]`,
		`[{"id":"chat:1","type":"group","name":"A\nB"}]`,
		`[{"id":"chat:1","type":"group","name":"A","topic":[1]}]`,
		`[{"id":"chat:1","type":"group","name":"A","topics":[1]}]`,
		`[{"id":"chat:1000000000000","type":"group","name":"A"}]`,
		`[{"id":"channel:997852516353","type":"channel","name":"A"}]`,
		`[{"id":"channel:1","type":"supergroup","name":"A","topics":[-1]}]`,
		`[{"id":"channel:1","type":"supergroup","name":"A","topics":[2,2]}]`,
		`[{"id":"channel:1","type":"supergroup","name":"A"},{"id":"channel:1","type":"channel","name":"B"}]`,
	} {
		if _, err := ParseTargets(bad, ""); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	const good = `[{"id":"chat:999999999999","type":"group","name":"Team"}]`
	if _, err := ParseTargets(good, "chat:1"); err == nil {
		t.Fatal("invalid default")
	}
	c, err := ParseTargets(good, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Resolve("", 0); err == nil {
		t.Fatal("implicit destination without default")
	}
	c, err = ParseTargets("", "-1000123456789")
	if err != nil || c.List()[0].ID != "channel:123456789" {
		t.Fatal(c, err)
	}
}
