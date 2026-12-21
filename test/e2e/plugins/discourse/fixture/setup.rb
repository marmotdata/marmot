# Bootstraps the forum for the discourse plugin test, run once with rails runner as the discourse user: site settings that let one account seed quickly, the admin account marmot that the API keys act as, Ada (whose email address is a privacy trap), a global key for seeding and tools, and a read-only key bound to marmot for discovery. It also unpins the welcome topic Discourse seeds, so the pinned topics are only the ones the test makes. Everything else is seeded through the REST API by discourse_test.go.
SiteSetting.tagging_enabled = true
SiteSetting.rate_limit_create_topic = 0
SiteSetting.rate_limit_create_post = 0
SiteSetting.unique_posts_mins = 0
SiteSetting.max_topics_per_day = 1000
SiteSetting.max_replies_in_first_day = 1000

marmot = User.find_by(username: "marmot") || User.create!(username: "marmot", name: "Marmot Bot", email: "marmot@private.e2e.test", password: "e2e-password-0000000000", active: true, approved: true, admin: true, trust_level: 4)
marmot.activate
ada = User.find_by(username: "ada") || User.create!(username: "ada", name: "Ada Lovelace", email: "ada@private.e2e.test", password: "e2e-password-0000000000", active: true, approved: true, trust_level: 2)
ada.activate

def key(description, raw, **attrs)
  ApiKey.find_by(description: description) || ApiKey.create!(description: description, created_by: Discourse.system_user, key_hash: ApiKey.hash_key(raw), truncated_key: raw[0..3], **attrs)
end
key("e2e admin", "e2eadminkey0000000000000000000000000000000000000000000000000000")
key("e2e read", "e2ereadkey00000000000000000000000000000000000000000000000000000", user: marmot, scope_mode: :read_only, api_key_scopes: [ApiKeyScope.new(resource: "global", action: "read")])

Topic.where(pinned_globally: true).each { |t| t.update_pinned(false) }
puts "e2e setup done"
