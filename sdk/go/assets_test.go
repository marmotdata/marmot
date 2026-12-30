package marmot

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/marmotdata/marmot/sdk/go/internal/gen/models"
)

func TestAnAssetKeepsEveryFieldOfTheAnswer(t *testing.T) {
	answer := &models.AssetResponse{}
	from := reflect.ValueOf(answer).Elem()
	for i := range from.NumField() {
		switch f := from.Field(i); f.Kind() {
		case reflect.String:
			f.SetString("x")
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Int64:
			f.SetInt(7)
		case reflect.Slice:
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		case reflect.Map:
			f.Set(reflect.MakeMap(f.Type()))
		case reflect.Interface:
			f.Set(reflect.ValueOf("x"))
		}
	}
	answer.MrnParts.Name = "x"
	got := reflect.ValueOf(assetOf(answer)).Elem()
	for i := range got.NumField() {
		name := got.Type().Field(i).Name
		if got.Field(i).IsZero() || !reflect.DeepEqual(got.Field(i).Interface(), from.FieldByName(name).Interface()) {
			t.Errorf("%s was lost", name)
		}
	}
}

func TestGetAndFindAnAsset(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("name") == "gone" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"asset not found"}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"1","name":"orders","mrn_parts":{"name":"orders"},"joins":[{"to":"shop.customers"}]}`))
	}))
	defer server.Close()
	c, err := NewClient(ClientOptions{Host: server.URL, APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	a, err := c.Assets.Get(t.Context(), "1")
	if err != nil || a.ID != "1" || a.MrnParts.Name != "orders" {
		t.Errorf("Get: %+v, %v", a, err)
	}
	if a, err = c.Assets.Find(t.Context(), LookupInput{Type: "Table", Service: "s", Name: "gone"}); a != nil || err != nil {
		t.Errorf("Find: %+v, %v", a, err)
	}
}
