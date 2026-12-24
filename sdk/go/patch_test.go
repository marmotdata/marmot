package marmot

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

// Every field of an update request must be able to say both "leave this" and "make this empty". A field that fails here needs extensions:"x-isnullable" (text, numbers, booleans) or extensions:"!x-omitempty" (maps) on the request struct in internal/api, then make swagger sdk-generate.
func TestUpdateRequestsTellLeavingFromEmptying(t *testing.T) {
	for _, req := range []any{
		models.UpdateAssetRequest{},
		models.UpdateDataProductRequest{},
		models.UpdateTermRequest{},
		models.UpdateTeamRequest{},
		models.UpdateUserInput{},
		models.UpdateServiceAccountRequest{},
		models.DocsUpdatePageRequest{},
	} {
		typ := reflect.TypeOf(req)
		for i := range typ.NumField() {
			f := typ.Field(i)
			key, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			t.Run(typ.Name()+"/"+key, func(t *testing.T) {
				untouched := sentFields(t, req)
				if v, sent := untouched[key]; sent && string(v) != "null" {
					t.Errorf("a field nobody set is sent as %s, which overwrites what is there", v)
				}
				emptied := reflect.New(typ).Elem()
				emptied.Field(i).Set(emptyOf(f.Type))
				if v, sent := sentFields(t, emptied.Interface())[key]; !sent || string(v) == "null" {
					t.Error("an emptied field is not sent, so it cannot be cleared")
				}
			})
		}
	}
}

func emptyOf(t reflect.Type) reflect.Value {
	switch t.Kind() {
	case reflect.Pointer:
		return reflect.New(t.Elem())
	case reflect.Slice:
		return reflect.MakeSlice(t, 0, 0)
	case reflect.Map:
		return reflect.MakeMap(t)
	case reflect.Interface:
		return reflect.ValueOf(map[string]any{})
	default:
		return reflect.Zero(t)
	}
}

func sentFields(t *testing.T, v any) map[string]json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Programs written before Patch existed rely on Update leaving alone every field they do not set.
func TestUpdateSkipsEmptyFields(t *testing.T) {
	var sent map[string]json.RawMessage
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			body, _ := io.ReadAll(r.Body)
			sent = nil
			if err := json.Unmarshal(body, &sent); err != nil {
				t.Errorf("reading %s: %v", body, err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "{}")
	}))
	defer srv.Close()
	c, err := NewClient(ClientOptions{Host: srv.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for name, update := range map[string]func(string) error{
		"asset": func(n string) error { _, err := c.Assets.Update(ctx, "1", UpdateAssetInput{Name: n}); return err },
		"data product": func(n string) error {
			_, err := c.DataProducts.Update(ctx, "1", UpdateDataProductInput{Name: n})
			return err
		},
		"term": func(n string) error { _, err := c.Glossary.Update(ctx, "1", UpdateTermInput{Name: n}); return err },
		"team": func(n string) error { _, err := c.Teams.Update(ctx, "1", UpdateTeamInput{Name: n}); return err },
		"user": func(n string) error { _, err := c.Users.Update(ctx, "1", UpdateUserInput{Name: n}); return err },
		"service account": func(n string) error {
			_, err := c.ServiceAccounts.Update(ctx, "1", UpdateServiceAccountInput{Name: n})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			for _, n := range []string{"", "orders"} {
				if err := update(n); err != nil {
					t.Fatal(err)
				}
				for key, v := range sent {
					if string(v) != "null" && (key != "name" || n == "") {
						t.Errorf("name %q also sent %s: %s", n, key, v)
					}
				}
				if n != "" && string(sent["name"]) != `"orders"` {
					t.Errorf("sent name %s", sent["name"])
				}
			}
		})
	}
}
