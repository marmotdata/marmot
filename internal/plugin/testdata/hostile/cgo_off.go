//go:build !cgo

package main

func cgoCheck() (bool, string) { return false, "built without cgo" }
