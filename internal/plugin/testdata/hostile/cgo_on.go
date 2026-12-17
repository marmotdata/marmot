//go:build cgo

package main

/*
#include <stdlib.h>
#include <string.h>

static int probe(void) {
	char *p = malloc(16);
	if (p == NULL) return 0;
	strcpy(p, "linked");
	int n = (int)strlen(p);
	free(p);
	return n;
}
*/
import "C"

// cgoCheck calls into the C library, which only works when the dynamic loader found it.
func cgoCheck() (bool, string) {
	return C.probe() == 6, "the C library answered"
}
