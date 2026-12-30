package pluginserve

import (
	"bytes"
	"encoding/json"
	"slices"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A plugin that refuses to change something because something else manages it answers with the SDK's ManagedError, which travels as a FailedPrecondition with an ErrorInfo. These are the SDK's names for what is in it: the managers as a JSON list, and the MRN of the target's asset.
const (
	managedReason    = "TARGET_MANAGED"
	managedDomain    = "plugin-sdk.marmotdata.io"
	managedKey       = "managed"
	managedTargetKey = "target_mrn"
)

// maxManagedBytes bounds what a refusal says about the managers. Above it they are left out whole, and the target still counts as managed.
const maxManagedBytes = 64 << 10

// managedDetails returns what a ManagedError carries beside its message, or nil when st is any other failure.
func managedDetails(st *status.Status) map[string]string {
	if st.Code() != codes.FailedPrecondition {
		return nil
	}
	for _, d := range st.Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetReason() == managedReason && info.GetDomain() == managedDomain {
			out := map[string]string{managedKey: info.GetMetadata()[managedKey]}
			if target := info.GetMetadata()[managedTargetKey]; target != "" {
				out[managedTargetKey] = target
			}
			return out
		}
	}
	return nil
}

// failure is a status error, with details as a ManagedError carries them when there are any.
func failure(code codes.Code, msg string, details map[string]string) error {
	st := status.New(code, msg)
	if details != nil {
		if with, err := st.WithDetails(&errdetails.ErrorInfo{Reason: managedReason, Domain: managedDomain, Metadata: details}); err == nil {
			st = with
		}
	}
	return st.Err()
}

// managed redacts the details of a ManagedError. Managers that are not the list they should be are left out, as the SDK does.
func (r *redaction) managed(details map[string]string) map[string]string {
	if details == nil {
		return nil
	}
	out := map[string]string{managedKey: "null"}
	if target := r.mrn(details[managedTargetKey]); target != "" {
		out[managedTargetKey] = target
	}
	var managers []map[string]any
	raw := []byte(details[managedKey])
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if !json.Valid(raw) || dec.Decode(&managers) != nil {
		return out
	}
	for _, m := range managers {
		for k, v := range m {
			if r.holds(k) {
				delete(m, k)
				continue
			}
			m[k] = r.value(v, k)
		}
	}
	if data, err := json.Marshal(managers); err == nil {
		out[managedKey] = string(data)
	}
	return out
}

// encodeManaged is the details of a failure as they travel to Marmot in place of an output, which the receipt covers. It is nil when there are none.
func encodeManaged(st *status.Status) []byte {
	details := managedDetails(st)
	if details == nil {
		return nil
	}
	data, err := json.Marshal(details)
	if err != nil || len(data) > maxManagedBytes {
		return []byte(`{"` + managedKey + `":"null"}`)
	}
	return data
}

// decodeManaged reads what encodeManaged wrote, or returns nil.
func decodeManaged(code codes.Code, data []byte) map[string]string {
	var details map[string]string
	if code != codes.FailedPrecondition || len(data) == 0 || json.Unmarshal(data, &details) != nil {
		return nil
	}
	for k := range details {
		if !slices.Contains([]string{managedKey, managedTargetKey}, k) {
			delete(details, k)
		}
	}
	return details
}
