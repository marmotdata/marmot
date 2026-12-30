package vanta

// FrameworkFields represents Vanta framework metadata fields. Progress counts are sent as statistics, not metadata, since they change with every test run.
// +marmot:metadata
type FrameworkFields struct {
	FrameworkID    string   `json:"framework_id" metadata:"framework_id" description:"Vanta's ID for the framework, such as soc2"`
	ShorthandName  string   `json:"shorthand_name" metadata:"shorthand_name" description:"The framework's short name, such as SOC 2"`
	Status         string   `json:"status" metadata:"status" description:"The framework's lifecycle status in the program: ACTIVE, DRAFT, SNOOZED, ARCHIVED or NEW_UPGRADE"`
	ActiveVariants []string `json:"active_variants" metadata:"active_variants" description:"The assessment tiers the program is on, such as Security for SOC 2"`
}

// ControlFields represents Vanta control metadata fields. The owner's email address is never read.
// +marmot:metadata
type ControlFields struct {
	ControlID        string   `json:"control_id" metadata:"control_id" description:"Vanta's ID for the control"`
	ExternalID       string   `json:"external_id" metadata:"external_id" description:"The control's reference, such as CRY-104"`
	Source           string   `json:"source" metadata:"source" description:"Where the control comes from: Vanta's library, or Custom"`
	Domains          []string `json:"domains" metadata:"domains" description:"The security domains the control belongs to, such as CRYPTOGRAPHIC_PROTECTIONS"`
	Frameworks       []string `json:"frameworks" metadata:"frameworks" description:"Short names of the catalogued frameworks the control is part of"`
	Role             string   `json:"role" metadata:"role" description:"The control's GDPR role, for a GDPR control"`
	CreatedAt        string   `json:"created_at" metadata:"created_at" description:"When the control was created; Vanta gives none for library controls"`
	UpdatedAt        string   `json:"updated_at" metadata:"updated_at" description:"When the control was last changed; Vanta gives none for library controls"`
	Owner            string   `json:"owner" metadata:"owner" description:"Display name of the control's owner"`
	Owners           []string `json:"owners" metadata:"owners" description:"Display name of the control's owner"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the control, and what opens it"`
}

// TestFields represents Vanta test metadata fields. The owner's email address and the entities a test checks are never read.
// +marmot:metadata
type TestFields struct {
	TestID           string   `json:"test_id" metadata:"test_id" description:"Vanta's ID for the test, such as aws-account-access-removed-on-termination"`
	Status           string   `json:"status" metadata:"status" description:"The test's status: OK, NEEDS_ATTENTION (failing), IN_PROGRESS, INVALID, NOT_APPLICABLE or DEACTIVATED"`
	Category         string   `json:"category" metadata:"category" description:"The test's category, such as Account security"`
	Integrations     []string `json:"integrations" metadata:"integrations" description:"IDs of the Vanta integrations the test reads from, such as aws"`
	Version          string   `json:"version" metadata:"version" description:"The test's version, as major.minor"`
	LatestFlipDate   string   `json:"latest_flip_date" metadata:"latest_flip_date" description:"When the test last changed between passing and failing"`
	Owner            string   `json:"owner" metadata:"owner" description:"Display name of the test's owner"`
	Owners           []string `json:"owners" metadata:"owners" description:"Display name of the test's owner"`
	TextClosedReason string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the test, and what opens it"`
}

// PolicyFields represents Vanta policy metadata fields.
// +marmot:metadata
type PolicyFields struct {
	PolicyID                string `json:"policy_id" metadata:"policy_id" description:"Vanta's ID for the policy, such as code-of-conduct-bsi"`
	Status                  string `json:"status" metadata:"status" description:"The policy's status: OK, or NEEDS_REMEDIATION"`
	ApprovedAt              string `json:"approved_at" metadata:"approved_at" description:"When the policy was last approved"`
	LatestVersionStatus     string `json:"latest_version_status" metadata:"latest_version_status" description:"The status of the policy's latest version: NOT_STARTED, DRAFT, PENDING_APPROVAL, APPROVED, RENEW_SOON or EXPIRED"`
	LatestApprovedVersionID string `json:"latest_approved_version_id" metadata:"latest_approved_version_id" description:"Vanta's ID for the policy's latest approved version"`
	URL                     string `json:"url" metadata:"url" description:"The latest approved version of the policy in Vanta, in English when there is an English copy"`
}

// VendorFields represents Vanta vendor metadata fields. Account managers, owners, contracts, sign-in details, notes and custom fields are never read.
// +marmot:metadata
type VendorFields struct {
	VendorID              string `json:"vendor_id" metadata:"vendor_id" description:"Vanta's ID for the vendor"`
	WebsiteURL            string `json:"website_url" metadata:"website_url" description:"The vendor's website"`
	Status                string `json:"status" metadata:"status" description:"The vendor's status: MANAGED, IN_PROCUREMENT or ARCHIVED"`
	InherentRiskLevel     string `json:"inherent_risk_level" metadata:"inherent_risk_level" description:"The vendor's inherent risk: CRITICAL, HIGH, MEDIUM, LOW or UNSCORED"`
	ResidualRiskLevel     string `json:"residual_risk_level" metadata:"residual_risk_level" description:"The vendor's risk once controls are applied: CRITICAL, HIGH, MEDIUM, LOW or UNSCORED"`
	Decision              string `json:"decision" metadata:"decision" description:"The latest decision on the vendor, such as APPROVED"`
	Headquarters          string `json:"headquarters" metadata:"headquarters" description:"The country of the vendor's headquarters, as an ISO 3166 alpha-3 code"`
	LastSecurityReview    string `json:"last_security_review" metadata:"last_security_review" description:"When the vendor's last security review was completed"`
	NextSecurityReviewDue string `json:"next_security_review_due" metadata:"next_security_review_due" description:"When the vendor's next security review is due"`
	ParentVendor          string `json:"parent_vendor" metadata:"parent_vendor" description:"Name of the vendor this one is an engagement of, such as a product of a larger company"`
}

// IntegrationFields represents Vanta integration metadata fields.
// +marmot:metadata
type IntegrationFields struct {
	IntegrationID       string   `json:"integration_id" metadata:"integration_id" description:"Vanta's ID for the integration, such as aws or github"`
	ResourceKinds       []string `json:"resource_kinds" metadata:"resource_kinds" description:"The kinds of resource Vanta reads through the integration, such as AsanaAccount"`
	Connections         int      `json:"connections" metadata:"connections" description:"How many connections of the integration are installed"`
	DisabledConnections int      `json:"disabled_connections" metadata:"disabled_connections" description:"How many of those connections Vanta has disabled, for example after a sign-in error"`
}
