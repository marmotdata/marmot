package pluginserve

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	gproto "google.golang.org/protobuf/proto"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// Approvals say which people agreed to a write. Today they are Marmot-signed: Marmot collects the approvals, enforcing who may approve and the two-person rule, and signs the result with an approval key of its own, which the serving process pins from enrolment like the query signing keys. The process recomputes what was approved from the request it is about to run and re-checks the count of distinct approvers, so a stolen query signing key cannot approve anything, and any approval can be spent only once, before it expires, on the very tool and state it names. A Marmot taken over with its approval key can approve on people's behalf; trust through the company's own identity provider is planned to close that.

// ApprovalDigestVersion versions ApprovalDigest's encoding. A change to the encoding is a new version, so an approval made under one can never verify under another.
const ApprovalDigestVersion = 1

// approvalDomain starts every approval digest, so it can never equal a hash of anything else.
var approvalDomain = []byte("marmot tool approval\x00")

// ApprovalSubject is everything an approval covers: the exact tool a person is shown and agrees to. Marmot signs the digest of it; the serving process computes it again from the request it received, and only that one is ever checked.
type ApprovalSubject struct {
	Source string
	Tool   string
	// Params is the tool's parameters as a JSON object, or empty for none. It is canonicalised before hashing, so any encoding of the same scalars gives the same digest.
	Params []byte
	// Precondition is the token from the plan the person reviewed.
	Precondition   string
	ManifestDigest string
	Origin         string
	// Actor is the audit subject the tool will run as, so an approval for a task's tool cannot be spent under another name.
	Actor string
	// ToolID is the tool's id in Marmot's log.
	ToolID    string
	ExpiresAt time.Time
	// Binding is the pipeline and the settings the tool was planned against, or nil on a runner outside Marmot.
	Binding *Binding
}

// ApprovalSubjectFor is the subject of a ToolCall, encoding its parameters exactly as the hub does when it sends them.
func ApprovalSubjectFor(call ToolCall, expiresAt time.Time) (ApprovalSubject, error) {
	var params []byte
	if len(call.Request.Params) > 0 {
		data, err := json.Marshal(call.Request.Params)
		if err != nil {
			return ApprovalSubject{}, fmt.Errorf("encoding the tool's parameters: %w", err)
		}
		params = data
	}
	return ApprovalSubject{
		Source:         call.Source,
		Tool:           call.Request.Tool,
		Params:         params,
		Precondition:   call.Request.Precondition,
		ManifestDigest: call.ManifestDigest,
		Origin:         call.Request.Origin,
		Actor:          call.Request.Identity,
		ToolID:         call.ID,
		ExpiresAt:      expiresAt,
		Binding:        call.Binding,
	}, nil
}

// ApprovalDigest returns the 32 bytes an approval is about, which Marmot's approval signature covers.
//
// Version 1 is SHA-256 over "marmot tool approval\x00", then the version as a big-endian uint32, then source, tool, canonical params, precondition, manifest digest, origin, actor and tool id, each as a big-endian uint32 length followed by its bytes, then expires_at as big-endian int64 unix seconds, then for a bound tool the pipeline's id and its settings' hash, each length-prefixed too. Canonical params are the JSON object with keys sorted, whole numbers in decimal, and strings and booleans as encoding/json writes them; nothing else is a valid parameter, so anything else fails. Length prefixes make the encoding unambiguous: no two subjects share a digest by moving bytes between fields.
func ApprovalDigest(s ApprovalSubject) ([]byte, error) {
	params, err := canonicalParams(s.Params)
	if err != nil {
		return nil, err
	}
	if s.ExpiresAt.IsZero() {
		return nil, errors.New("an approval needs an expiry")
	}
	if err := s.Binding.check(); err != nil {
		return nil, err
	}
	h := sha256.New()
	h.Write(approvalDomain)
	_ = binary.Write(h, binary.BigEndian, uint32(ApprovalDigestVersion))
	for _, field := range [][]byte{
		[]byte(s.Source), []byte(s.Tool), params, []byte(s.Precondition),
		[]byte(s.ManifestDigest), []byte(s.Origin), []byte(s.Actor), []byte(s.ToolID),
	} {
		_ = binary.Write(h, binary.BigEndian, uint32(len(field))) //nolint:gosec // G115: every field is bounded far below 4 GiB by maxApprovalBytes and the query limits
		h.Write(field)
	}
	_ = binary.Write(h, binary.BigEndian, s.ExpiresAt.Unix())
	s.Binding.writeTo(h)
	return h.Sum(nil), nil
}

// canonicalParams re-encodes a tool's parameters so the hub's encoding and the serving process's agree whatever decoder sat between them. Parameters are scalars only, so a nested value, null or a fraction is refused rather than given some canonical form.
func canonicalParams(data []byte) ([]byte, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return []byte("{}"), nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil {
		return nil, errors.New("the tool's parameters are not a JSON object")
	}
	if dec.More() {
		return nil, errors.New("the tool's parameters are followed by more JSON")
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		switch x := v.(type) {
		case string, bool:
			out[k] = x
		case json.Number:
			n, err := strconv.ParseInt(string(x), 10, 64)
			if err != nil {
				return nil, fmt.Errorf("parameter %s is not a whole number", k)
			}
			out[k] = n
		default:
			return nil, fmt.Errorf("parameter %s is not a string, whole number or boolean", k)
		}
	}
	// encoding/json writes map keys sorted.
	return json.Marshal(out)
}

// ApprovalTrustMarmot is the one approval trust mode today: Marmot signs, with its approval key, which people approved. The serving process trusts that signature, not the people directly, so a Marmot taken over can approve on anyone's behalf; what it cannot do is spend an approval on any other tool, twice, late, or with fewer people than the policy asks for. Trust through the company's own identity provider (oidc) is planned.
const ApprovalTrustMarmot = "marmot"

// approvalSignatureDomain starts every approval signature, so the approval key's signature over anything else can never be an approval. The approval key is also its own key, never the query signing key, so nothing signed as a query can be one either.
var approvalSignatureDomain = []byte("marmot tool approval signature v1\x00")

const (
	// maxApprovalAge is the most a policy may set max_age to.
	maxApprovalAge = time.Hour
	// defaultApprovalAge applies when the policy sets no max_age.
	defaultApprovalAge = 15 * time.Minute
	// maxApprovalBytes bounds a serialised Approval before it is parsed.
	maxApprovalBytes = 16 << 10
	// maxApprovalApprovers bounds the people one approval names.
	maxApprovalApprovers = 8
	maxApproverIDLength  = 64
	maxApproverNameBytes = 255
	maxApprovalSig       = 128
)

// Approval is Marmot's statement that people approved one tool, as the hub sends it: when it expires, who approved and Marmot's signature over both and the tool's digest. Build it with Hub.SignApproval.
type Approval struct {
	ExpiresAt time.Time  `json:"expires_at"`
	Approvers []Approver `json:"approvers"`
	// Rule names what Marmot made the approval under when it was not the usual people approving this very tool: ApprovalRuleSoleAdmin or ApprovalRuleStanding, or empty for none. It is signed with the rest.
	Rule string `json:"rule,omitempty"`
	// Standing is set when, and only when, Rule is ApprovalRuleStanding. It is signed with the rest.
	Standing  *Standing `json:"standing,omitempty"`
	Signature []byte    `json:"signature"`
}

// ApprovalRuleStanding marks an approval nobody gave for this tool in particular: the one approver agreed earlier that this tool may run on this target until a date. A serving process takes it only where its policy says approvals.standing, which PolicySummary.Standing reports.
const ApprovalRuleStanding = "standing"

// Standing is what somebody agreed to in advance, as Marmot applied it to one tool. The approver's ApprovedAt is when they agreed. Times are signed as whole seconds.
type Standing struct {
	// RuleID is the id of the rule Marmot keeps it as.
	RuleID string `json:"rule_id"`
	// Target is the target the tool's plan named, byte for byte, never a wider scope the rule may have in Marmot.
	Target string `json:"target"`
	// ToolVersion is the ToolSpec.Version it was given for.
	ToolVersion int       `json:"tool_version"`
	Until       time.Time `json:"until"`
	// SignedAt is when Marmot applied it to this tool.
	SignedAt time.Time `json:"signed_at"`
}

const (
	maxRuleIDLength    = 64
	maxStandingTarget  = 1024
	standingWantsOne   = "a standing approval names exactly one approver"
	standingIncomplete = "a standing approval says which rule, tool version and target it is for, until when, and when it was signed"
)

// checkStanding refuses a standing approval that says less than it must, or whose dates cannot be.
func (a *Approval) checkStanding() error {
	st := a.Standing
	switch {
	case st == nil || st.RuleID == "" || st.Target == "" || st.ToolVersion < 1 || !after1970(st.Until) || !after1970(st.SignedAt):
		return errors.New(standingIncomplete)
	case len(st.RuleID) > maxRuleIDLength || !printable(st.RuleID) || len(st.Target) > maxStandingTarget || !printable(st.Target):
		return errors.New("a standing approval's rule or target is not valid")
	case len(a.Approvers) != 1:
		return errors.New(standingWantsOne)
	case !after1970(a.Approvers[0].ApprovedAt) || a.Approvers[0].ApprovedAt.Unix() > st.SignedAt.Unix():
		return errors.New("a standing approval was signed before it was given")
	case a.ExpiresAt.Unix() > st.Until.Unix():
		return errors.New("the approval expires after the standing approval it was made under")
	}
	return nil
}

func after1970(t time.Time) bool { return t.Unix() > 0 }

// message is st on the wire, or nil.
func (st *Standing) message() *pb.StandingApproval {
	if st == nil {
		return nil
	}
	return &pb.StandingApproval{RuleId: st.RuleID, Target: st.Target, ToolVersion: int64(st.ToolVersion), UntilUnix: st.Until.Unix(), SignedAtUnix: st.SignedAt.Unix()}
}

// standingOf is message read back.
func standingOf(m *pb.StandingApproval) *Standing {
	if m == nil {
		return nil
	}
	return &Standing{RuleID: m.RuleId, Target: m.Target, ToolVersion: int(m.ToolVersion), Until: time.Unix(m.UntilUnix, 0).UTC(), SignedAt: time.Unix(m.SignedAtUnix, 0).UTC()}
}

// ApprovalRuleSoleAdmin marks a destructive tool approved by one person because Marmot found nobody else who may approve it: an admin, freshly signed in, who typed the target's name. It is a claim, not a permission: a serving process whose policy asks for two approvers runs it only if that policy itself accepts a sole admin, which PolicySummary.SoleAdmin reports.
const ApprovalRuleSoleAdmin = "sole_admin"

// checkRule refuses a rule nothing defines, a sole admin's approval by any number but one, and a standing approval that is not whole.
func (a *Approval) checkRule() error {
	switch {
	case a.Rule == ApprovalRuleStanding:
		return a.checkStanding()
	case a.Standing != nil:
		return errors.New("an approval that is not a standing one says it is")
	case a.Rule == "":
		return nil
	case a.Rule != ApprovalRuleSoleAdmin:
		return fmt.Errorf("approval rule %q is not known", a.Rule)
	case len(a.Approvers) != 1:
		return errors.New("a sole admin's approval names exactly one approver")
	}
	return nil
}

// Approver is one person who approved, as Marmot identifies them.
type Approver struct {
	UserID     string    `json:"user_id"`
	Name       string    `json:"name"`
	ApprovedAt time.Time `json:"approved_at"`
}

// ApprovalSignedMessage is what the approval key signs: the domain, the tool's ApprovalDigest (which covers its expiry), then the number of approvers as a big-endian uint32 and each approver as its user id and name, each a big-endian uint32 length and its bytes, and when it approved as big-endian int64 unix seconds.
func ApprovalSignedMessage(digest []byte, approvers []Approver) []byte {
	var b bytes.Buffer
	b.Write(approvalSignatureDomain)
	b.Write(digest)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(approvers))) //nolint:gosec // G115: checkApprovers bounds approvers to maxApprovalApprovers
	for _, a := range approvers {
		for _, field := range []string{a.UserID, a.Name} {
			_ = binary.Write(&b, binary.BigEndian, uint32(len(field))) //nolint:gosec // G115: ids and names are bounded by checkApprovers
			b.WriteString(field)
		}
		_ = binary.Write(&b, binary.BigEndian, a.ApprovedAt.Unix())
	}
	return b.Bytes()
}

// ApprovalSignedMessageUnder is ApprovalSignedMessage for an approval made under rule: the same bytes, then the rule as a big-endian uint32 length and its bytes. With no rule it is ApprovalSignedMessage unchanged. The number of approvers comes before them, so the rule can never be read as part of one.
func ApprovalSignedMessageUnder(rule string, digest []byte, approvers []Approver) []byte {
	msg := ApprovalSignedMessage(digest, approvers)
	if rule == "" {
		return msg
	}
	msg = binary.BigEndian.AppendUint32(msg, uint32(len(rule))) //nolint:gosec // G115: checkRule admits one short constant
	return append(msg, rule...)
}

// SignedMessage is what the approval key signs for a over the tool's digest: ApprovalSignedMessageUnder its rule, and for a standing approval then its rule id and target, each as a big-endian uint32 length and its bytes, and its tool version, until and signed at as big-endian int64, the times in unix seconds.
func (a *Approval) SignedMessage(digest []byte) []byte {
	msg := ApprovalSignedMessageUnder(a.Rule, digest, a.Approvers)
	if a.Standing == nil {
		return msg
	}
	for _, field := range []string{a.Standing.RuleID, a.Standing.Target} {
		msg = binary.BigEndian.AppendUint32(msg, uint32(len(field))) //nolint:gosec // G115: checkStanding bounds both
		msg = append(msg, field...)
	}
	for _, n := range []int64{int64(a.Standing.ToolVersion), a.Standing.Until.Unix(), a.Standing.SignedAt.Unix()} {
		msg = binary.BigEndian.AppendUint64(msg, uint64(n)) //nolint:gosec // G115: the same bytes, read back as int64
	}
	return msg
}

// checkApprovers bounds an approval's approvers: a few, each with a printable id and name, no person twice.
func checkApprovers(approvers []Approver) error {
	if len(approvers) == 0 || len(approvers) > maxApprovalApprovers {
		return fmt.Errorf("an approval names between 1 and %d approvers", maxApprovalApprovers)
	}
	seen := map[string]bool{}
	for i, a := range approvers {
		if a.UserID == "" || len(a.UserID) > maxApproverIDLength || !printable(a.UserID) {
			return fmt.Errorf("approver %d has no valid user id", i+1)
		}
		if len(a.Name) > maxApproverNameBytes || !printable(a.Name) {
			return fmt.Errorf("approver %d has an invalid name", i+1)
		}
		if seen[a.UserID] {
			return fmt.Errorf("approver %s is named twice", a.UserID)
		}
		seen[a.UserID] = true
	}
	return nil
}

func printable(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// SignApproval signs approval for call as it will be sent, with the active approval key. It refuses an approval the serving process would refuse for its shape, so a bad one fails here rather than at the runner.
func (h *Hub) SignApproval(call ToolCall, approval *Approval) error {
	if approval == nil {
		return errors.New("no approval to sign")
	}
	if err := checkApprovers(approval.Approvers); err != nil {
		return err
	}
	if err := approval.checkRule(); err != nil {
		return err
	}
	subject, err := ApprovalSubjectFor(call, approval.ExpiresAt)
	if err != nil {
		return err
	}
	digest, err := ApprovalDigest(subject)
	if err != nil {
		return err
	}
	sig, err := h.keyring.SignApproval(approval.SignedMessage(digest))
	if err != nil {
		return fmt.Errorf("signing the approval: %w", err)
	}
	approval.Signature = sig
	return nil
}

// encodeApproval serialises an approval for the signed Query, refusing early what every serving process would refuse.
func encodeApproval(a *Approval) ([]byte, error) {
	if a == nil {
		return nil, nil
	}
	if err := checkApprovers(a.Approvers); err != nil {
		return nil, err
	}
	if err := a.checkRule(); err != nil {
		return nil, err
	}
	if len(a.Signature) == 0 || len(a.Signature) > maxApprovalSig {
		return nil, errors.New("the approval is not signed")
	}
	msg := &pb.Approval{Version: ApprovalDigestVersion, ExpiresAtUnix: a.ExpiresAt.Unix(), Signature: a.Signature, Rule: a.Rule, Standing: a.Standing.message()}
	for _, ap := range a.Approvers {
		msg.Approvers = append(msg.Approvers, &pb.Approver{UserId: ap.UserID, Name: ap.Name, ApprovedAtUnix: ap.ApprovedAt.Unix()})
	}
	data, err := gproto.Marshal(msg)
	if err != nil {
		return nil, err
	}
	if len(data) > maxApprovalBytes {
		return nil, errors.New("the approval is too large")
	}
	return data, nil
}

// ApprovalsPolicy is how the serving process trusts approvals of its writes.
type ApprovalsPolicy struct {
	// Trust is how approvals are verified. "marmot", the only mode today, trusts approvals Marmot signed with its approval key, pinned from enrolment like the query signing keys. "oidc", approvals signed by the company's own identity provider, is planned.
	Trust string `yaml:"trust"`
	// MaxAge refuses an approval that expires further ahead than this, at most an hour; 15 minutes when unset.
	MaxAge time.Duration `yaml:"max_age"`
	// KeyFingerprint, when set, is the only approval key accepted: sha256:<hex> of its SubjectPublicKeyInfo, as `marmot admin serve-keys` shows it. Without it any approval key pinned from enrolment is.
	KeyFingerprint string `yaml:"key_fingerprint"`
	// SoleAdmin accepts one approver in place of two for a tool of the highest risk, when Marmot signed that nobody else may approve it and that the one who did is an admin: ApprovalRuleSoleAdmin. False when unset, so two people are always needed. It changes nothing else about an approval.
	SoleAdmin bool `yaml:"sole_admin"`
	// Standing accepts an approval somebody gave in advance, ApprovalRuleStanding, for a tool below the highest risk that can be undone or mends itself and needs no more than one approver. False when unset, so somebody approves every change.
	Standing bool `yaml:"standing"`
}

// load checks the approvals section, so a mistake fails at start rather than refusing the first approval.
func (ap *ApprovalsPolicy) load() error {
	switch ap.Trust {
	case ApprovalTrustMarmot:
	case "":
		return errors.New("approvals: trust is required; the only value accepted today is marmot (Marmot-signed approvals)")
	case "oidc":
		return errors.New("approvals: trust: oidc is planned and not supported yet; use trust: marmot")
	default:
		return fmt.Errorf("approvals: trust %q is not supported; the only value accepted today is marmot", ap.Trust)
	}
	if ap.MaxAge == 0 {
		ap.MaxAge = defaultApprovalAge
	}
	if ap.MaxAge < 0 || ap.MaxAge > maxApprovalAge {
		return fmt.Errorf("approvals: max_age must be more than zero and at most %s", maxApprovalAge)
	}
	if ap.KeyFingerprint != "" {
		fp, err := ParseCAFingerprint(ap.KeyFingerprint)
		if err != nil {
			return errors.New("approvals: key_fingerprint must be sha256: followed by 64 hex digits")
		}
		ap.KeyFingerprint = fp
	}
	return nil
}

// Describe is how the startup log and the docs name the trust mode, so nobody mistakes it for stronger protection than it is.
func (ap *ApprovalsPolicy) Describe() string {
	if ap == nil {
		return "none: every write that needs approval is refused"
	}
	out := "Marmot-signed"
	if ap.SoleAdmin {
		out += ", and one admin may approve a tool of the highest risk when nobody else can"
	}
	if ap.Standing {
		out += ", and a tool that can be undone may run on a standing approval that somebody gave for it on one target"
	}
	return out
}

// approvalNeed is how many distinct people a tool needs and which of them count.
type approvalNeed struct {
	required int
	// destructive is set for a tool of the highest risk, the only kind a sole admin may approve alone.
	destructive bool
	// standable is set for a tool that may run on a standing approval, and version is the tool's own.
	standable bool
	version   int
	// approvers narrows who counts, by user id or name; empty means anyone Marmot names.
	approvers []string
}

// verifiedApproval is an approval that passed every check, ready to be claimed and recorded.
type verifiedApproval struct {
	digest    []byte
	rule      string
	standing  *Standing
	expiresAt time.Time
	approvers []*pb.Approver
}

// appliedAt is when Marmot made the approval for this very tool, which tells whether it could have been used before: for a standing one when it was signed, else when the first approver gave it.
func (v *verifiedApproval) appliedAt() time.Time {
	if v.standing != nil {
		return v.standing.SignedAt
	}
	first := time.Unix(v.approvers[0].ApprovedAtUnix, 0)
	for _, a := range v.approvers[1:] {
		if at := time.Unix(a.ApprovedAtUnix, 0); at.Before(first) {
			first = at
		}
	}
	return first
}

func (v *verifiedApproval) names() []string {
	if v == nil {
		return nil
	}
	names := make([]string, 0, len(v.approvers))
	for _, a := range v.approvers {
		names = append(names, a.Name+" ("+a.UserId+")")
	}
	return names
}

// ApprovalKeyFingerprint is the form an approval key is pinned in with approvals.key_fingerprint: the SHA-256 of its SubjectPublicKeyInfo, as sha256:<hex>.
func ApprovalKeyFingerprint(pub *ecdsa.PublicKey) string {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return ""
	}
	return CAFingerprint(der)
}

// requiredUnder is how many approvers need asks for once the rule Marmot signed is applied. It is the only place one person is taken for two, and only for a tool of the highest risk, where this process's own policy says so.
func (ap *ApprovalsPolicy) requiredUnder(a *Approval, need approvalNeed, now time.Time) (int, error) {
	rule, approvers := a.Rule, len(a.Approvers)
	switch {
	case rule == ApprovalRuleStanding:
		return need.required, ap.acceptsStanding(a, need, now)
	case a.Standing != nil:
		return 0, a.checkRule()
	case rule == "":
		return need.required, nil
	case rule != ApprovalRuleSoleAdmin:
		return 0, fmt.Errorf("it was made under the rule %q, which this process does not know", rule)
	case !ap.SoleAdmin:
		return 0, errors.New("it is a sole admin's, and the policy does not accept a sole admin")
	case !need.destructive:
		return 0, errors.New("it is a sole admin's, which only a tool of the highest risk may run on")
	case approvers != 1:
		return 0, errors.New("a sole admin's approval names exactly one approver")
	}
	return min(need.required, 1), nil
}

// acceptsStanding refuses a standing approval this process does not take for need's tool now. Its target is checked by whoever can ask the plugin for one.
func (ap *ApprovalsPolicy) acceptsStanding(a *Approval, need approvalNeed, now time.Time) error {
	switch {
	case !ap.Standing:
		return errors.New("it is a standing approval, and the policy does not accept those")
	case !need.standable:
		return errors.New("it is a standing approval, and somebody has to approve a tool of the highest risk, or one that cannot be undone, each time")
	case need.required > 1:
		return fmt.Errorf("it is a standing approval, and the policy wants %d people to approve this tool each time", need.required)
	}
	if err := a.checkStanding(); err != nil {
		return err
	}
	switch st := a.Standing; {
	case st.ToolVersion != need.version:
		return fmt.Errorf("the standing approval is for version %d of the tool, and this is version %d", st.ToolVersion, need.version)
	case now.After(st.Until):
		return errors.New("the standing approval has ended")
	case st.SignedAt.After(now.Add(envelopeSkew)):
		return errors.New("the standing approval was signed in the future; check the clocks of Marmot and of this process")
	}
	return nil
}

// mayStand reports whether a tool may run on a standing approval at all, by what its own plugin says of it. Anything not known to be safe enough is not.
func mayStand(spec pluginsdk.ToolSpec) bool {
	return (spec.Risk == pluginsdk.RiskBounded || spec.Risk == pluginsdk.RiskCostly) &&
		(spec.Reversibility == pluginsdk.ReversibilityReversible || spec.Reversibility == pluginsdk.ReversibilitySelfHealing)
}

// claimsStanding reports whether data says it is a standing approval. Nothing of it is verified.
func claimsStanding(data []byte) bool {
	var msg pb.Approval
	return len(data) > 0 && len(data) <= maxApprovalBytes && gproto.Unmarshal(data, &msg) == nil && msg.Rule == ApprovalRuleStanding
}

// verifyApproval checks an approval against the approval keys this process pinned and a digest computed from the request itself: the signature, which covers the rule it was made under, the expiry and the policy's max_age, and enough distinct approvers that the tool's own narrowing admits.
func (ap *ApprovalsPolicy) verifyApproval(data []byte, subject ApprovalSubject, need approvalNeed, keys []*ecdsa.PublicKey, now time.Time) (*verifiedApproval, error) {
	if len(data) == 0 {
		return nil, errors.New("the tool needs an approval and carries none")
	}
	if ap == nil {
		return nil, errors.New("no approvers configured: the policy has no approvals section")
	}
	if len(data) > maxApprovalBytes {
		return nil, errors.New("the approval is too large")
	}
	var msg pb.Approval
	if err := gproto.Unmarshal(data, &msg); err != nil {
		return nil, errors.New("the approval does not parse")
	}
	if msg.Version != ApprovalDigestVersion {
		return nil, fmt.Errorf("approval version %d is not supported", msg.Version)
	}
	expires := time.Unix(msg.ExpiresAtUnix, 0)
	switch {
	case now.After(expires):
		return nil, errors.New("the approval has expired")
	case expires.Sub(now) > ap.MaxAge:
		return nil, fmt.Errorf("the approval expires more than the policy's max_age of %s ahead", ap.MaxAge)
	}
	approvers := make([]Approver, 0, len(msg.Approvers))
	for _, a := range msg.Approvers {
		approvers = append(approvers, Approver{UserID: a.UserId, Name: a.Name, ApprovedAt: time.Unix(a.ApprovedAtUnix, 0)})
	}
	if err := checkApprovers(approvers); err != nil {
		return nil, err
	}
	subject.ExpiresAt = expires
	digest, err := ApprovalDigest(subject)
	if err != nil {
		return nil, err
	}
	signed := &Approval{ExpiresAt: expires, Approvers: approvers, Rule: msg.Rule, Standing: standingOf(msg.Standing)}
	trusted := keys
	if ap.KeyFingerprint != "" {
		trusted = nil
		for _, k := range keys {
			if ApprovalKeyFingerprint(k) == ap.KeyFingerprint {
				trusted = append(trusted, k)
			}
		}
	}
	if len(trusted) == 0 {
		return nil, errors.New("no approval key is pinned that the policy accepts")
	}
	if len(msg.Signature) == 0 || len(msg.Signature) > maxApprovalSig ||
		!signedByAny(trusted, nil, signed.SignedMessage(digest), msg.Signature) {
		// A signature over another digest or rule is an approval of something else, or not Marmot's approval key at all.
		return nil, errors.New("it is not signed by Marmot's approval key for this tool")
	}
	required, err := ap.requiredUnder(signed, need, now)
	if err != nil {
		return nil, err
	}
	counted := 0
	for _, a := range approvers {
		if a.ApprovedAt.After(expires) {
			return nil, fmt.Errorf("approver %s approved after the approval expired", a.UserID)
		}
		if len(need.approvers) == 0 || slices.Contains(need.approvers, a.UserID) || slices.Contains(need.approvers, a.Name) {
			counted++
		}
	}
	if counted < required {
		return nil, fmt.Errorf("the tool needs %d distinct approvers the policy admits and the approval has %d", required, counted)
	}
	out := &verifiedApproval{digest: digest, rule: msg.Rule, standing: signed.Standing, expiresAt: expires}
	for _, a := range msg.Approvers {
		out.approvers = append(out.approvers, &pb.Approver{UserId: a.UserId, Name: a.Name, ApprovedAtUnix: a.ApprovedAtUnix})
	}
	return out, nil
}

// spentApprovals remembers every approval digest accepted, so an approval runs at most once. None is ever dropped, because a clock that is put back would bring an approval that had expired into force again. The audit log holds the same digests, and a restart reads them back.
type spentApprovals struct {
	mu    sync.Mutex
	spent map[string]struct{}
}

func newSpentApprovals() *spentApprovals {
	return &spentApprovals{spent: map[string]struct{}{}}
}

// claim records digest as spent and reports whether it was not spent already. When it expires and what the clock says make no difference.
func (s *spentApprovals) claim(digest []byte, _, _ time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := hex.EncodeToString(digest)
	if _, ok := s.spent[key]; ok {
		return false
	}
	s.spent[key] = struct{}{}
	return true
}

// load records the digests of approvals the audit log says were spent, and returns how many of them could still be in force.
func (s *spentApprovals) load(entries []AuditEntry, now time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, e := range entries {
		if e.ApprovalDigest == "" {
			continue
		}
		s.spent[e.ApprovalDigest] = struct{}{}
		if e.ApprovalExpiresAt != nil && !now.After(e.ApprovalExpiresAt.Add(envelopeSkew)) {
			n++
		}
	}
	return n
}
