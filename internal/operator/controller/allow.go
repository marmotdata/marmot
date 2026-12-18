package controller

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	runsv1alpha1 "github.com/marmotdata/marmot/internal/operator/api/v1alpha1"
)

const (
	// maxAllowHosts, maxAllowSockets and maxAllowPaths match the CRD's MaxItems for spec.allow.
	maxAllowHosts   = 64
	maxAllowSockets = 16
	maxAllowPaths   = 32
)

var (
	allowHostPattern = regexp.MustCompile(`^[^\s/]+:[0-9]{1,5}$`)
	allowPathPattern = regexp.MustCompile(`^(/[A-Za-z0-9._-]+)+$`)
	// allowReserved are where the pod keeps its pipeline file and credentials, which no allowance may reach.
	allowReserved = []string{configMountPath, "/var/run/secrets", "/run/secrets"}
)

// validateAllow repeats the CRD's CEL rules for spec.allow, so a Run created with admission validation bypassed or an older CRD still cannot allow a plugin the pod's pipeline file or credentials. The plugin sandbox refuses /var/run/secrets itself as well.
func validateAllow(a *runsv1alpha1.RunAllow) error {
	if a == nil {
		return nil
	}
	var errs []error
	if len(a.Hosts) > maxAllowHosts || len(a.UnixSockets) > maxAllowSockets || len(a.Paths) > maxAllowPaths {
		errs = append(errs, fmt.Errorf("allow takes at most %d hosts, %d unixSockets and %d paths", maxAllowHosts, maxAllowSockets, maxAllowPaths))
	}
	for _, h := range a.Hosts {
		if len(h) > 261 || !allowHostPattern.MatchString(h) {
			errs = append(errs, fmt.Errorf("allow host %q must be host:port", h))
		}
	}
	check := func(kind, p string, contains bool) {
		if len(p) > 255 || !allowPathPattern.MatchString(p) || hasDotSegment(p) {
			errs = append(errs, fmt.Errorf("allow %s %q must be an absolute path without . or .. segments", kind, p))
			return
		}
		for _, r := range allowReserved {
			if p == r || strings.HasPrefix(p, r+"/") || (contains && strings.HasPrefix(r, p+"/")) {
				errs = append(errs, fmt.Errorf("allow %s %q overlaps %s", kind, p, r))
			}
		}
	}
	for _, s := range a.UnixSockets {
		check("unix socket", s, false)
	}
	for _, p := range a.Paths {
		check("path", p, true)
	}
	return errors.Join(errs...)
}
