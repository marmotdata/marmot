package auth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/user"
)

// ChatClientID marks the token a chat turn acts with. As a client's token it is not the person's own sign-in, so every check for one refuses it.
const ChatClientID = "marmot-chat"

// ChatTokenTTL is the longest a chat token lasts, enough for one turn.
const ChatTokenTTL = 15 * time.Minute

var (
	// ErrChatToken is returned for a chat token used anywhere but in a call the assistant makes inside the process, or whose claims are not those of one.
	ErrChatToken = errors.New("a chat token is only for the assistant's own calls")
	// ErrAudience is returned when what a channel's audience may do cannot be told, and nothing is then allowed.
	ErrAudience = errors.New("could not tell what the channel's audience may do")
	// ErrNoMembers is an ErrAudience for a team nobody active is in, or that is gone.
	ErrNoMembers = fmt.Errorf("%w: the team has no active member", ErrAudience)
)

// AudienceResolver says what the people who read a channel may all do. An error allows nothing.
type AudienceResolver interface {
	Audience(ctx context.Context, teamID string) (Principal, error)
}

// GenerateChatToken issues the token for one chat turn of u. audienceTeamID is the team whose channel the answer is posted in, and empty only when u alone reads it. The token never leaves the process: do not log, store or send it.
func (s *service) GenerateChatToken(ctx context.Context, u *user.User, audienceTeamID string, ttl time.Duration) (string, error) {
	switch {
	case u == nil || u.ID == "":
		return "", errors.New("cannot generate a chat token for nobody")
	case !u.Active:
		return "", ErrUserInactive
	case ttl <= 0 || ttl > ChatTokenTTL:
		return "", fmt.Errorf("a chat token lasts at most %s", ChatTokenTTL)
	}
	if audienceTeamID != "" {
		if err := uuid.Validate(audienceTeamID); err != nil {
			return "", ErrAudience
		}
	}
	return s.generate(ctx, NewUserPrincipal(u), nil, func(c *Claims) {
		c.ClientID = ChatClientID
		c.AuthMethod = AuthMethodChat
		c.AuthTime = jwt.NewNumericDate(time.Unix(0, 0))
		c.ChatAudience = &audienceTeamID
		c.ExpiresAt = jwt.NewNumericDate(c.IssuedAt.Add(ttl))
	})
}

// chat reports whether the claims are a chat token's and the team they are narrowed to, empty for a turn only its person reads. Anything that looks like a chat token in one way must be one in every way, so a claim that is missing or wrong refuses the token and never widens it.
func (c *Claims) chat() (teamID string, isChat bool, err error) {
	if c.ClientID != ChatClientID && c.AuthMethod != AuthMethodChat && c.ChatAudience == nil {
		return "", false, nil
	}
	if c.ClientID != ChatClientID || c.AuthMethod != AuthMethodChat || c.ChatAudience == nil || c.GrantID != "" || c.PrincipalType != "" || c.SessionEpoch == "" ||
		c.AuthTime == nil || c.AuthTime.Unix() != 0 || c.IssuedAt == nil || c.ExpiresAt == nil || c.ExpiresAt.Sub(c.IssuedAt.Time) > ChatTokenTTL {
		return "", true, ErrChatToken
	}
	if *c.ChatAudience != "" && uuid.Validate(*c.ChatAudience) != nil {
		return "", true, ErrChatToken
	}
	return *c.ChatAudience, true, nil
}

// checkChat refuses a chat token outside a call the assistant makes in the process. A request from the network never carries that mark, which is set on a new context where such a call begins, so a chat token that got out opens nothing.
func checkChat(ctx context.Context, c *Claims) error {
	_, isChat, err := c.chat()
	if err != nil {
		return err
	}
	if isChat && !origin.IsAssistant(ctx) {
		return ErrChatToken
	}
	return nil
}

// Narrow returns asker held to what audience may do as well: it is asker in name, and may do only what both may. With no audience it may do nothing, and with no asker there is nobody.
func Narrow(asker, audience Principal) Principal {
	if asker == nil {
		return nil
	}
	return narrowed{Principal: asker, audience: audience}
}

// IsNarrowed reports whether p is held to a channel's audience. Such a principal gets nothing for being who it is, such as its own notifications or what it owns, since the audience is not them.
func IsNarrowed(p Principal) bool {
	_, ok := p.(narrowed)
	return ok
}

type narrowed struct {
	Principal
	audience Principal
}

func (n narrowed) IsAdmin() bool {
	return n.audience != nil && n.Principal.IsAdmin() && n.audience.IsAdmin()
}

func (n narrowed) HasPermission(resourceType, action string) bool {
	return n.audience != nil && n.Principal.HasPermission(resourceType, action) && n.audience.HasPermission(resourceType, action)
}

func (n narrowed) Roles() []string {
	if n.audience == nil {
		return []string{}
	}
	theirs := n.audience.Roles()
	return slices.DeleteFunc(slices.Clone(n.Principal.Roles()), func(r string) bool { return !slices.Contains(theirs, r) })
}

// Permissions lists what either side names that both may do, since an admin may do more than its own list says.
func (n narrowed) Permissions() []string {
	out := []string{}
	if n.audience == nil {
		return out
	}
	for _, key := range slices.Concat(n.Principal.Permissions(), n.audience.Permissions()) {
		if resource, action, ok := strings.Cut(key, ":"); ok && !slices.Contains(out, key) && n.HasPermission(resource, action) {
			out = append(out, key)
		}
	}
	return out
}

// narrowedRole names the one role of a narrowed person who is not an admin. It only has to differ from AdminRoleName, as nothing else is decided by a role's name.
const narrowedRole = "(channel)"

// AsUser is the person with their roles replaced by one that holds only what is left to them, so code that reads permissions from the user is held to the same.
func (n narrowed) AsUser() *user.User {
	u := n.Principal.AsUser()
	if u == nil {
		return nil
	}
	held := *u
	role := user.Role{Name: narrowedRole}
	if n.IsAdmin() {
		role.Name = AdminRoleName
	}
	for _, key := range n.Permissions() {
		resource, action, _ := strings.Cut(key, ":")
		role.Permissions = append(role.Permissions, user.Permission{Name: key, ResourceType: resource, Action: action})
	}
	held.Roles = []user.Role{role}
	return &held
}

// principalTypeAudience is only ever the other side of Narrow. No token resolves to it.
const principalTypeAudience PrincipalType = "audience"

// audience is what every member of a team may do.
type audience struct {
	teamID      string
	admin       bool
	roles       []string
	permissions []string
}

func (a audience) ID() string            { return a.teamID }
func (a audience) Type() PrincipalType   { return principalTypeAudience }
func (a audience) DisplayName() string   { return "Channel audience" }
func (a audience) AuditSubject() string  { return "audience" }
func (a audience) Roles() []string       { return a.roles }
func (a audience) Permissions() []string { return a.permissions }
func (a audience) IsAdmin() bool         { return a.admin }
func (a audience) AsUser() *user.User    { return nil }
func (a audience) HasPermission(resourceType, action string) bool {
	return a.admin || slices.Contains(a.permissions, resourceType+":"+action)
}

// FlatAudience is AudienceResolver over Marmot's roles, where a team holds no permissions of its own: its audience may do what every active member may.
type FlatAudience struct {
	db *pgxpool.Pool
}

// NewFlatAudience returns the audience of teams kept in db.
func NewFlatAudience(db *pgxpool.Pool) *FlatAudience { return &FlatAudience{db: db} }

// Audience implements AudienceResolver. It reads members, roles and permissions in one statement, so it never mixes two moments. An admin among others counts for what the admin role lists, which is what a route asks of them too. A team with no active member, or that is gone, is ErrNoMembers.
func (f *FlatAudience) Audience(ctx context.Context, teamID string) (Principal, error) {
	if f == nil || f.db == nil || teamID == "" {
		return nil, ErrAudience
	}
	a := audience{teamID: teamID}
	var members int
	if err := f.db.QueryRow(ctx, `
		WITH member AS (SELECT DISTINCT u.id FROM team_members tm JOIN users u ON u.id = tm.user_id WHERE tm.team_id::text = $1 AND u.active),
		held AS (SELECT DISTINCT m.id AS member_id, r.id AS role_id, r.name::text AS name FROM member m JOIN user_roles ur ON ur.user_id = m.id JOIN roles r ON r.id = ur.role_id WHERE r.deleted_at IS NULL)
		SELECT (SELECT COUNT(*) FROM member),
			ARRAY(SELECT name FROM held GROUP BY name HAVING COUNT(DISTINCT member_id) = (SELECT COUNT(*) FROM member) ORDER BY name),
			ARRAY(SELECT p.resource_type || ':' || p.action FROM held h JOIN role_permissions rp ON rp.role_id = h.role_id JOIN permissions p ON p.id = rp.permission_id
				GROUP BY 1 HAVING COUNT(DISTINCT h.member_id) = (SELECT COUNT(*) FROM member) ORDER BY 1)`, teamID).Scan(&members, &a.roles, &a.permissions); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrAudience, err)
	}
	if members == 0 {
		return nil, ErrNoMembers
	}
	a.admin = slices.Contains(a.roles, AdminRoleName)
	return a, nil
}

// IsVisitor reports whether p is nobody or somebody without an account, whom anonymous access lets in.
func IsVisitor(p Principal) bool {
	return p == nil || p.AsUser() != nil && p.AsUser().Username == "anonymous"
}
