The Cloudflare plugin shows which of your services are open to the internet, through what and to whom. It catalogues your domains, their DNS records, your tunnels with the names they publish and the Access applications in front of them.

A tunnel is linked to each name it publishes, and that to the DNS record leading there. An Access application is linked to the names it covers. Every name says who can reach it, from anyone to nobody, and why.

## Before you start

Marmot needs an API token that can only read:

1. Sign in to Cloudflare and open [this link](https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=%5B%7B%22key%22%3A%22zone%22%2C%22type%22%3A%22read%22%7D%2C%7B%22key%22%3A%22dns%22%2C%22type%22%3A%22read%22%7D%2C%7B%22key%22%3A%22access%22%2C%22type%22%3A%22read%22%7D%5D&accountId=*&zoneId=all&name=Marmot). It fills in the form for a new token.
2. Add the account permission **Cloudflare Tunnel** with **Read**, which a link can't fill in.
3. Continue to the summary, create the token and copy it. Cloudflare shows it once.

Paste the token into Marmot. The token should then have these four permissions:

- **Zone Read** and **DNS Read** for your domains
- **Cloudflare Tunnel Read** and **Access: Apps and Policies Read** for your account

To keep a domain out of Marmot, choose the domains when you make the token. A token that belongs to the account works too.

Marmot only reads. If the token seems able to change something, the plugin's tools say so and still work.

## When a permission is missing

A run fails and names the permission that is missing, and the catalog keeps what it knew. If you don't want to give it, add that part to the parts to leave out in the advanced settings. That takes the part out of the catalog.

Without the Access applications, Marmot says "unknown" for every name that Access could protect.

## What "who can reach" means

Marmot works it out from your settings in Cloudflare and never visits a name. When it can't be sure, it gives the more open answer or "unknown".

- A DNS record that isn't proxied leads visitors straight to the address, and Access can't stop them. Whether something answers there depends on your router.
- An Access policy that names only a sign-in method or a country lets in anyone who has an account there or is in that country. Marmot shows this as "anyone who signs in".
- A wildcard such as `*.example.com` in Access covers one level of names. A wildcard DNS record answers for deeper ones too, such as `a.b.example.com`.
- Marmot can't see inside a rule group, so check yourself that a group doesn't include everyone.

Names that Workers, Pages, load balancers or other Cloudflare products serve without a DNS record don't appear.

## Tunnels set up on their machine

If a tunnel is configured in a file next to `cloudflared`, Cloudflare doesn't know where it leads. Marmot then shows the tunnel and the DNS records that point at it, but not the services. Cloudflare also doesn't say which machine runs a tunnel, so a service is shown as the address the tunnel uses for it and isn't linked to a container or server.

## What Marmot leaves out

Marmot doesn't read or keep the tokens tunnels run with, the secrets of applications or passwords in a service's address. The people an Access policy names and the notes on DNS records are left out as well. An Access policy is shown with its name and the kinds of conditions it has.

TXT records and other records that lead nowhere are left out, because they often hold verification codes. So are Access applications for other companies' services and bookmarks.

## Naming

All DNS records of one name and type are one asset. A tunnel and an Access application are named by their ID, so they stay the same asset when you rename them.
