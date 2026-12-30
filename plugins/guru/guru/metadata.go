package guru

// CollectionFields represents Guru collection metadata fields
// +marmot:metadata
type CollectionFields struct {
	CollectionID         string `json:"collection_id" metadata:"collection_id" description:"Guru collection ID"`
	CollectionType       string `json:"collection_type" metadata:"collection_type" description:"internal for a collection written in Guru, external for one synced from another tool"`
	PublicCardsEnabled   bool   `json:"public_cards_enabled" metadata:"public_cards_enabled" description:"Whether cards in the collection may be shared publicly"`
	SyncType             string `json:"sync_type" metadata:"sync_type" description:"Tool an external collection is synced from, such as confluence or google_drive"`
	VerificationInterval int    `json:"verification_interval_days" metadata:"verification_interval_days" description:"Default number of days between verifications for new cards in the collection"`
	CreatedAt            string `json:"created_at" metadata:"created_at" description:"When the collection was created"`
	URL                  string `json:"url" metadata:"url" description:"Collection URL in Guru"`
}

// FolderFields represents Guru folder metadata fields
// +marmot:metadata
type FolderFields struct {
	FolderID     string `json:"folder_id" metadata:"folder_id" description:"Guru folder ID"`
	CollectionID string `json:"collection_id" metadata:"collection_id" description:"ID of the collection holding the folder"`
	ParentID     string `json:"parent_folder_id" metadata:"parent_folder_id" description:"ID of the folder this one is nested in, if any"`
	UpdatedAt    string `json:"updated_at" metadata:"updated_at" description:"When the folder was last changed"`
	URL          string `json:"url" metadata:"url" description:"Folder URL in Guru"`
}

// CardFields represents Guru card metadata fields
// +marmot:metadata
type CardFields struct {
	CardID               string   `json:"card_id" metadata:"card_id" description:"Guru card ID"`
	CollectionID         string   `json:"collection_id" metadata:"collection_id" description:"ID of the collection holding the card"`
	FolderIDs            []string `json:"folder_ids" metadata:"folder_ids" description:"IDs of the catalogued folders the card sits in; a card can sit in several"`
	Tags                 []string `json:"tags" metadata:"tags" description:"Guru tags on the card"`
	VerificationState    string   `json:"verification_state" metadata:"verification_state" description:"trusted when the card is verified; needs_verification or stale when it is due; none or synced_no_verification when it is not verified in Guru"`
	VerificationReason   string   `json:"verification_reason" metadata:"verification_reason" description:"Why a card needs verification: update, new_verifier, question, requested, expired or automation"`
	VerificationType     string   `json:"verification_type" metadata:"verification_type" description:"relative when the card is due a set number of days after each verification, absolute for a fixed date, manual for never"`
	VerificationInterval int      `json:"verification_interval_days" metadata:"verification_interval_days" description:"Number of days between verifications"`
	LastVerified         string   `json:"last_verified" metadata:"last_verified" description:"When the card was last verified"`
	LastVerifiedBy       string   `json:"last_verified_by" metadata:"last_verified_by" description:"Display name of the person who last verified the card, when owner and verifier names are included"`
	NextVerification     string   `json:"next_verification" metadata:"next_verification" description:"When the card is next due for verification"`
	Verifiers            []string `json:"verifiers" metadata:"verifiers" description:"Display names of the people and groups responsible for verifying the card, when owner and verifier names are included"`
	Owner                string   `json:"owner" metadata:"owner" description:"Display name of the card's owner, when owner and verifier names are included"`
	ShareStatus          string   `json:"share_status" metadata:"share_status" description:"Who can see the card: team or public. Private cards are left out"`
	CreatedAt            string   `json:"created_at" metadata:"created_at" description:"When the card was created"`
	UpdatedAt            string   `json:"updated_at" metadata:"updated_at" description:"When the card was last changed"`
	URL                  string   `json:"url" metadata:"url" description:"Card URL in Guru"`
	TextClosedReason     string   `json:"text_closed_reason" metadata:"text_closed_reason" description:"Why search and assistants do not read the text of the card, and what opens it"`
}
