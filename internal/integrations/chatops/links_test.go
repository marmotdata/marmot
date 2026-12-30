package chatops

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

func TestACodeLinksOnceAndIsKeptOnlyAsAHash(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	code, err := w.svc.CreateLinkCode(w.ctx, w.alice.ID, "telegram")
	require.NoError(t, err)
	assert.Equal(t, "/start "+code.Code, code.Command)
	assert.Equal(t, []LinkURL{{Name: "Space one", URL: "https://t.me/marmot_bot?start=" + code.Code}}, code.URLs)
	plain, ok := normaliseCode(code.Code)
	require.True(t, ok)
	assert.Zero(t, w.count(`chat_link_codes c WHERE c::text ILIKE '%' || $1 || '%' OR encode(code_sha256, 'escape') LIKE '%' || $1 || '%'`, plain))
	assert.Equal(t, 1, w.count(`chat_link_codes`))
	assert.Zero(t, w.count(`chat_link_codes WHERE code_sha256 = sha256($1)`, []byte(plain)), "the hash is keyed")

	assert.Contains(t, w.say(h, "U1", chat.CommandLink, strings.ToLower(code.Code)), "alice")
	assert.Equal(t, "alice", w.linkedTo("U1"))
	assert.Contains(t, w.say(h, "U2", chat.CommandLink, code.Code), "wrong or has expired")
	assert.Empty(t, w.linkedTo("U2"))
	assert.Equal(t, 1, w.count(`chat_link_events WHERE action = 'linked' AND method = 'code' AND user_id = $1 AND external_user_id = 'U1'`, w.alice.ID))
}

func TestACodeUsedByManyAtOnceLinksOne(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	code := w.code(w.alice)
	var wg sync.WaitGroup
	buttons := map[string]string{}
	for _, who := range []string{"U1", "U2", "U3", "U4", "U5", "U6"} {
		out := h.Command(w.ctx, chat.Command{EventID: who, Actor: actor(who), Direct: true, Name: chat.CommandLink, Arg: code})
		require.Len(t, out.Buttons, 1)
		buttons[who] = out.Buttons[0].ID
	}
	for who, id := range buttons {
		wg.Go(func() {
			h.Press(w.ctx, chat.Press{EventID: "press " + who, Actor: actor(who), Direct: true, ButtonID: id})
		})
	}
	wg.Wait()
	assert.Equal(t, 1, w.count(`chat_account_links`))
	assert.Equal(t, 1, w.count(`chat_link_events`))
}

func TestACodeExpiresAndANewOneReplacesTheLast(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	first := w.code(w.alice)
	second := w.code(w.alice)
	assert.Contains(t, w.say(h, "U1", chat.CommandLink, first), "wrong or has expired")
	w.now = w.now.Add(linkCodeTTL)
	assert.Contains(t, w.say(h, "U1", chat.CommandLink, second), "wrong or has expired")
	assert.Zero(t, w.count(`chat_account_links`))
}

func TestACodeIsForThePlatformItWasMadeFor(t *testing.T) {
	w := newWorld(t, newPlatform("discord"))
	h := w.handler(w.connect("one-a"))
	code, err := w.svc.CreateLinkCode(w.ctx, w.alice.ID, "discord")
	require.NoError(t, err)
	assert.Contains(t, w.say(h, "U1", chat.CommandLink, code.Code), "wrong or has expired")
	_, err = w.svc.CreateLinkCode(w.ctx, w.alice.ID, "irc")
	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid)
}

func TestWrongCodesLockAnAccountOut(t *testing.T) {
	w := newWorld(t)
	conn := w.connect("one-a")
	h := w.handler(conn)
	for range maxWrongCodes {
		assert.Contains(t, w.say(h, "U1", chat.CommandLink, "AAAA-AAAA"), "wrong or has expired")
	}
	code := w.code(w.alice)
	assert.Contains(t, w.say(h, "U1", chat.CommandLink, code), "Too many")

	// Another replica, or this one after a restart, knows too
	w.svc = w.service(w.conns, nil)
	h = w.handler(conn)
	w.now = w.now.Add(lockoutFor / 2)
	assert.Contains(t, w.say(h, "U1", chat.CommandLink, code), "Too many")
	assert.Zero(t, w.count(`chat_account_links`))
	assert.Contains(t, w.say(h, "U2", chat.CommandLink, code), "alice", "another account is not held back")

	// Trying on while locked out does not make it longer
	w.now = w.now.Add(lockoutFor / 2)
	assert.Contains(t, w.say(h, "U1", chat.CommandLink, w.code(w.bob)), "bob")
	assert.Zero(t, w.count(`chat_link_attempts WHERE external_user_id = 'U1'`), "a right code clears the count")
}

func TestManyWrongCodesAtOnceDoNotPassTheLimit(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	var mu sync.Mutex
	allowed := 0
	var wg sync.WaitGroup
	for range 4 * maxWrongCodes {
		wg.Go(func() {
			ok, err := w.svc.store.countAttempt(w.ctx, actor("U1"), w.now)
			assert.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			if ok {
				allowed++
			}
		})
	}
	wg.Wait()
	assert.Equal(t, maxWrongCodes, allowed)
}

func TestAPersonHasOneAccountInAWorkspace(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	w.say(h, "U1", chat.CommandLink, w.code(w.alice))
	w.say(h, "U2", chat.CommandLink, w.code(w.alice))
	assert.Empty(t, w.linkedTo("U1"))
	assert.Equal(t, "alice", w.linkedTo("U2"))
	assert.Equal(t, 1, w.count(`chat_link_events WHERE external_user_id = 'U2' AND replaced_external_user_id = 'U1'`))
}

func TestAnAccountOfSomeoneElseIsUnlinkedFirst(t *testing.T) {
	for _, provider := range []string{"telegram", "slack"} {
		t.Run(provider, func(t *testing.T) {
			w := newWorld(t, newPlatform("slack"))
			token := "one-a"
			c, err := w.conns.Create(w.ctx, w.editor(), ConnectionInput{Provider: provider, BotToken: &token})
			require.NoError(t, err)
			h := w.handler(c)
			w.link(w.alice.ID, provider, "one", "U1")
			w.link(w.bob.ID, provider, "one", "U2")
			code := w.codeFor(provider, w.bob.ID)
			run := func(id, name, arg string) chat.Outgoing {
				a := actor("U1")
				a.Provider = provider
				return h.Command(w.ctx, chat.Command{EventID: id, Actor: a, Direct: true, Name: name, Arg: arg})
			}
			out := run("1", chat.CommandLink, code)
			assert.Contains(t, out.Text, "Unlink it first")
			assert.NotContains(t, out.Text, "alice")
			assert.Empty(t, out.Buttons)
			assert.Equal(t, 1, w.count(`chat_account_links WHERE user_id = $1 AND external_user_id = 'U1'`, w.alice.ID))
			assert.Equal(t, 1, w.count(`chat_account_links WHERE user_id = $1 AND external_user_id = 'U2'`, w.bob.ID), "nothing is replaced either")

			// Then the same code still works
			run("2", chat.CommandUnlink, "")
			out = run("3", chat.CommandLink, code)
			assert.Contains(t, out.Text, "bob")
		})
	}
}

func TestAnAddressAsksBeforeItLinks(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	out := w.ask(h, "U1", chat.CommandLink, w.code(w.alice))
	assert.Contains(t, out.Text, "Link to Marmot user alice?")
	require.Len(t, out.Buttons, 1)
	assert.Empty(t, w.linkedTo("U1"), "nothing is linked before it is pressed")

	assert.Contains(t, w.press(h, "U2", out.Buttons[0].ID), "Only the person")
	assert.Empty(t, w.linkedTo("U2"))
	assert.Contains(t, w.press(h, "U1", out.Buttons[0].ID), "Linked to Marmot user alice")
	assert.Equal(t, "alice", w.linkedTo("U1"))
	assert.Contains(t, w.press(h, "U1", out.Buttons[0].ID), "wrong or has expired", "it links once")

	// Another code of theirs changes nothing, so nothing is asked
	assert.Contains(t, w.ask(h, "U1", chat.CommandLink, w.code(w.alice)).Text, "Linked to Marmot user alice")

	late := w.ask(h, "U3", chat.CommandLink, w.code(w.bob))
	require.Len(t, late.Buttons, 1)
	w.now = w.now.Add(linkCodeTTL)
	assert.Contains(t, w.press(h, "U3", late.Buttons[0].ID), "wrong or has expired")
	assert.Empty(t, w.linkedTo("U3"))
}

func TestAPersonHearsOfALinkAndTheReplacedAccountToo(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	w.say(h, "U1", chat.CommandLink, w.code(w.alice))
	w.svc.telling.Wait()
	require.Len(t, w.notified, 1)
	assert.Contains(t, w.notified[0], w.alice.ID)
	assert.Contains(t, w.notified[0], "Name of U1")
	assert.Contains(t, w.notified[0], "Space one")
	assert.Empty(t, w.fake.Texts())

	w.say(h, "U2", chat.CommandLink, w.code(w.alice))
	w.svc.telling.Wait()
	require.Len(t, w.notified, 2)
	assert.Contains(t, w.notified[1], "Name of U2")
	calls := w.fake.Calls()
	require.Len(t, calls, 1)
	assert.Equal(t, "dm-U1", calls[0].To.ChannelID)
	assert.Contains(t, calls[0].Out.Text, "no longer linked")
}

func TestSigningOutEverywhereEndsLinksAndCodes(t *testing.T) {
	for name, signOut := range map[string]func(w *world) error{
		"sign out everywhere": func(w *world) error { return w.users.InvalidateSessions(w.ctx, w.alice.ID) },
		"a password to change": func(w *world) error {
			return w.users.RequirePasswordChange(w.ctx, w.alice.ID)
		},
		"a password someone else set": func(w *world) error {
			password := "another-long-password"
			_, err := w.users.Update(w.ctx, w.alice.ID, user.UpdateUserInput{Password: &password})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			h := w.handler(w.connect("one-a"))
			w.say(h, "U1", chat.CommandLink, w.code(w.alice))
			w.say(h, "U2", chat.CommandLink, w.code(w.bob))
			code := w.code(w.alice)
			require.NoError(t, signOut(w))
			assert.Empty(t, w.linkedTo("U1"))
			assert.Contains(t, w.say(h, "U3", chat.CommandLink, code), "wrong or has expired")
			assert.Equal(t, "bob", w.linkedTo("U2"), "nobody else is unlinked")
			assert.Equal(t, 1, w.count(`chat_link_events WHERE action = 'unlinked' AND method = 'signed_out' AND user_id = $1 AND external_user_id = 'U1'`, w.alice.ID))

			w.exec(`UPDATE users SET name = 'Alice B' WHERE id = $1`, w.bob.ID)
			assert.Equal(t, "bob", w.linkedTo("U2"))
		})
	}
}

func TestAnAccountIsNeverMatchedByItsName(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	a := actor("U1")
	a.Name = "alice"
	_, _, err := w.svc.LinkedUser(w.ctx, a)
	require.ErrorIs(t, err, ErrNotLinked)
}

func TestALinkStopsWithItsUser(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	w.say(h, "U1", chat.CommandLink, w.code(w.alice))
	w.exec(`DELETE FROM role_permissions USING permissions p WHERE p.id = permission_id AND p.name = 'link_chat'`)
	assert.Empty(t, w.linkedTo("U1"), "without permission to use chat")
	_, err := w.svc.CreateLinkCode(w.ctx, w.alice.ID, "telegram")
	require.ErrorIs(t, err, ErrNotLinked)
	w.exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'user' AND p.name = 'link_chat'`)
	require.Equal(t, "alice", w.linkedTo("U1"))

	code := w.code(w.alice)
	w.exec(`UPDATE users SET active = FALSE WHERE id = $1`, w.alice.ID)
	assert.Empty(t, w.linkedTo("U1"))
	assert.Contains(t, w.say(h, "U2", chat.CommandLink, code), "wrong or has expired", "a code of someone who has since left")
}

func TestNobodyIsLinkedToOneOfMarmotsOwnUsers(t *testing.T) {
	w := newWorld(t)
	w.connect("one-a")
	w.exec(`UPDATE users SET username = 'scheduler' WHERE id = $1`, w.alice.ID)
	_, err := w.svc.CreateLinkCode(w.ctx, w.alice.ID, "telegram")
	require.ErrorIs(t, err, ErrNotLinked)
}

func TestUnlinkingIsRecordedWithWhoDidIt(t *testing.T) {
	w := newWorld(t)
	conn := w.connect("one-a")
	h := w.handler(conn)
	link := func() *Link {
		t.Helper()
		w.say(h, "U1", chat.CommandLink, w.code(w.alice))
		links, err := w.svc.Links(w.ctx, w.alice.ID)
		require.NoError(t, err)
		require.Len(t, links, 1)
		return links[0]
	}
	link()
	assert.Contains(t, w.say(h, "U1", chat.CommandUnlink, ""), "no longer linked")
	assert.Contains(t, w.say(h, "U1", chat.CommandUnlink, ""), "is not linked")

	l := link()
	require.ErrorIs(t, w.svc.DeleteLink(w.ctx, w.bob.ID, l.ID), ErrNotFound, "someone else's")
	require.NoError(t, w.svc.DeleteLink(w.ctx, w.alice.ID, l.ID))

	l = link()
	all, err := w.svc.LinkedUsers(w.ctx, conn.ID)
	require.NoError(t, err)
	require.Len(t, all, 1)
	assert.Equal(t, "alice", all[0].Username)
	require.NoError(t, w.svc.DeleteLinkAsAdmin(w.ctx, w.editor(), l.ID))
	require.ErrorIs(t, w.svc.DeleteLinkAsAdmin(w.ctx, w.editor(), "not an id"), ErrNotFound)

	for method, by := range map[string]string{"chat": "", "marmot": "", "admin": w.admin.ID} {
		assert.Equal(t, 1, w.count(`chat_link_events WHERE action = 'unlinked' AND method = $1 AND COALESCE(actor_user_id::text, '') = $2`, method, by), method)
	}
}

func TestNothingIsHeardFromAWorkspaceNobodyConnected(t *testing.T) {
	w := newWorld(t)
	conn := w.connect("one-a")
	heard := &talk{}
	w.svc.SetConversation(heard)
	h := w.handler(conn)
	other := chat.Actor{Provider: "telegram", WorkspaceID: "two", UserID: "U1"}
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: other, Text: "hello"}))
	assert.Equal(t, replyNotConnected, h.Command(w.ctx, chat.Command{EventID: "2", Actor: other, Name: chat.CommandLink, Arg: w.code(w.alice)}).Text)
	assert.Equal(t, replyNotConnected, h.Press(w.ctx, chat.Press{EventID: "3", Actor: other, ButtonID: "b"}).Reply)
	assert.Empty(t, heard.messages)
	assert.Empty(t, heard.presses)

	// Connected, but heard by another bot's listener, which handles it
	w.connect("two-a")
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "4", Actor: other, Text: "hello"}))
	assert.Empty(t, heard.messages)
}

func TestAnEventIsHandledOnce(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	heard := &talk{fail: errors.New("the queue is full")}
	w.svc.SetConversation(heard)
	in := chat.Inbound{EventID: "m", Actor: actor("U1"), Text: "hello"}
	require.ErrorIs(t, h.Message(w.ctx, in), heard.fail)
	heard.fail = nil
	for range 3 {
		require.NoError(t, h.Message(w.ctx, in))
		h.Command(w.ctx, chat.Command{EventID: "c", Actor: actor("U1"), Name: chat.CommandNew})
		h.Press(w.ctx, chat.Press{EventID: "p", Actor: actor("U1"), ButtonID: "b"})
	}
	require.Len(t, heard.messages, 1, "one that could not be queued is taken when it comes again")
	assert.Equal(t, "Space one", heard.messages[0].Actor.WorkspaceName)
	assert.Len(t, heard.commands, 1)
	assert.Len(t, heard.presses, 1)

	code := w.code(w.alice)
	cmd := chat.Command{EventID: "l", Actor: actor("U1"), Name: chat.CommandLink, Arg: code}
	out := h.Command(w.ctx, cmd)
	assert.Contains(t, out.Text, "alice")
	assert.Equal(t, "U1", out.OnlyTo, "not said to a whole channel")
	assert.True(t, h.Command(w.ctx, cmd).Empty(), "the same command again")
}

func TestNothingIsRecordedOfWhatComesTooFast(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	heard := &talk{full: true}
	w.svc.SetConversation(heard)
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: actor("U1"), Text: "hello"}))
	assert.Equal(t, replyTooFast, h.Command(w.ctx, chat.Command{EventID: "2", Actor: actor("U1"), Name: chat.CommandLink, Arg: "AAAA-AAAA"}).Text)
	assert.Equal(t, replyTooFast, h.Press(w.ctx, chat.Press{EventID: "3", Actor: actor("U1"), ButtonID: "b"}).Reply)
	assert.Equal(t, 1, heard.heldBack)
	assert.Empty(t, heard.messages)
	assert.Zero(t, w.count(`chat_seen`))
	assert.Zero(t, w.count(`chat_link_attempts`))
}

func TestALinkCodeIsNotPrinted(t *testing.T) {
	c := LinkCode{Provider: "slack", Code: "ABCD-EFGH", ExpiresAt: time.Now()}
	assert.NotContains(t, c.String()+c.GoString(), "ABCD")
}

func TestAMentionWhereNobodyConnectedMarmotIsHandedOverForThat(t *testing.T) {
	w := newWorld(t)
	h := w.handler(w.connect("one-a"))
	heard := &talk{}
	w.svc.SetConversation(heard)
	from := actor("U1")
	from.WorkspaceID = "elsewhere"
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "1", Actor: from, Text: "hello"}))
	require.NoError(t, h.Message(w.ctx, chat.Inbound{EventID: "2", Actor: from, Direct: true, Text: "hello"}))
	require.Len(t, heard.lost, 1, "a direct message from a stranger's workspace is left alone")
	assert.Equal(t, "elsewhere", heard.lost[0].Actor.WorkspaceID)
	assert.Empty(t, heard.messages)
	assert.Zero(t, w.count(`chat_seen`))
}

func TestHowToLinkOpensThePageThatMakesACode(t *testing.T) {
	out := HowToLink("slack", "https://marmot.example"+LinkPath("slack"))
	require.Len(t, out.Buttons, 1)
	assert.Equal(t, "https://marmot.example/account/chat?link=slack", out.Buttons[0].URL, "it names no account and holds no code")
	assert.Contains(t, out.Text, "`/marmot link`")
	assert.Contains(t, HowToLink("telegram", "").Text, "under Account, Chat accounts, then send it here with `/start`", "with no address to open")
}
