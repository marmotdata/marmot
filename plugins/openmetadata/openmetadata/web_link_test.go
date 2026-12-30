package openmetadata

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWebLink(t *testing.T) {
	for in, want := range map[string]string{
		"":                                 "",
		"https://h/x?project=me#a":         "https://h/x?project=me#a",
		"https://h/x?b=2&a=%C3%A9+x&a=1":   "https://h/x?b=2&a=%C3%A9+x&a=1",
		"https://h/x?projectKey=ME&view=1": "https://h/x?projectKey=ME&view=1",
		"https://h/x?keyword=a&country_code=nl&monkey=b":       "https://h/x?keyword=a&country_code=nl&monkey=b",
		"https://h/x?authuser=0&passenger=1":                   "https://h/x?authuser=0&passenger=1",
		"https://h/x?next=https%3A%2F%2Fg%2Fy%3Fa%3D1":         "https://h/x?next=https%3A%2F%2Fg%2Fy%3Fa%3D1",
		"https://h/#/dash/7?tab=2":                             "https://h/#/dash/7?tab=2",
		"https://h/x?code=US&key=orders&id=1":                  "https://h/x?code=US&key=orders&id=1",
		"https://h/x?key=orders_2024&sid=42":                   "https://h/x?key=orders_2024&sid=42",
		"https://h/x?tokens=4096&show_password=false&token=":   "https://h/x?tokens=4096&show_password=false&token=",
		"https://h/x?q=50%25&id=1":                             "https://h/x?q=50%25&id=1",
		"https://h/x;v=1/y?next=https://g/x@v1":                "https://h/x;v=1/y?next=https://g/x@v1",
		"https://h/x;token=p4ss?id=1":                          "https://h/x?id=1",
		"https://h/x?password=letmein&code=4%2F0Ab-p4ss&id=1":  "https://h/x?id=1",
		"https://h/x?pin=4821&id=1":                            "https://h/x?id=1",
		"https://h/x?%2574oken=p4ss%2525zz&id=1":               "https://h/x?id=1",
		"/relative?tab=2":                                      "/relative?tab=2",
		"https://h/x?id=1&token=p4ss&view=2":                   "https://h/x?id=1&view=2",
		"https://h/x?Access_Token=p4ss":                        "https://h/x",
		"https://h/x?key=p4ss&id=1":                            "https://h/x?id=1",
		"https://h/x?apiKey=p4ss&api_key=p4ss&api-key=p4ss":    "https://h/x",
		"https://h/x?sig=p4ss&sv=1&code=p4ss&password=p4ss":    "https://h/x?sv=1",
		"https://h/x?X-Amz-Signature=p4ss&X-Amz-Date=1":        "https://h/x?X-Amz-Date=1",
		"https://h/x?%74oken=p4ss&id=1":                        "https://h/x?id=1",
		"https://h/x?id=1;token=p4ss":                          "https://h/x",
		"https://h/x?next=https%3A%2F%2Fg%3Ftoken%3Dp4ss&id=1": "https://h/x?id=1",
		"https://h/x?next=https%3A%2F%2Fu%3Ap4ss%40g&id=1":     "https://h/x?id=1",
		"https://h/x#access_token=p4ss":                        "https://h/x",
		"https://h/#/dash/7?token=p4ss":                        "https://h/",
		"https://h/x?bad=%zzp4ss&id=1":                         "https://h/x?id=1",
		"https://u:p4ss@h/x?project=me":                        "https://h/x",
		"https://u:p4 ss@h/x":                                  "",
	} {
		assert.Equal(t, want, webLink(in), "%q", in)
	}
}
