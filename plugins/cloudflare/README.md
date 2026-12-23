The Cloudflare plugin shows which of your services are open to the internet, through what and to whom. It catalogues your domains, their DNS records, your tunnels with the names they publish and the Access applications in front of them.

A tunnel is linked to each name it publishes, and that to the DNS record leading there. An Access application is linked to the names it covers. Every name says who can reach it, from anyone to only your own network, or that Marmot can't tell, and why.

## Before you start

Marmot needs an API token that can only read:

1. Sign in to Cloudflare and open [this link](https://dash.cloudflare.com/profile/api-tokens?permissionGroupKeys=%5B%7B%22key%22%3A%22zone%22%2C%22type%22%3A%22read%22%7D%2C%7B%22key%22%3A%22dns%22%2C%22type%22%3A%22read%22%7D%2C%7B%22key%22%3A%22access%22%2C%22type%22%3A%22read%22%7D%5D&accountId=*&zoneId=all&name=Marmot). It fills in the form for a new token.
2. Add the account permission **Cloudflare Tunnel** with **Read**, which a link can't fill in.
3. Select **Continue to summary**.
4. Select **Create Token**.
5. Copy the token. Cloudflare shows it once.
6. In Marmot, add a Cloudflare pipeline, paste the token and run it.

Then open any DNS record or tunnel route in the catalog to see who can reach it. You can also ask an assistant that may use the plugin's tools what is open to the internet.

The token should have these four permissions:

- **Zone Read** and **DNS Read** for your domains
- **Cloudflare Tunnel Read** and **Access: Apps and Policies Read** for your account

If your Access policies use rule groups, you can add the account permission **Access: Groups Read**. Without it, a name that rests on one is shown as "unknown".

To keep a domain out of Marmot, choose the domains when you make the token. A token that belongs to the account works too.

Marmot only reads. If the token seems able to change something, the plugin's tools say so and still work.

## When a permission is missing

A run warns and names the permission that is missing. The catalog keeps what it knew about that part, and everything else is brought up to date. If you don't want to give the permission, add that part to the parts to leave out in the advanced settings. That ends the warning and takes the part out of the catalog.

A run also warns about a tunnel that Cloudflare has no settings for, such as one you never finished setting up.

An older Marmot can't keep a part. There the run fails with the same reasons, and nothing is removed.

Without the Access applications, Marmot says "unknown" for every name that Access could protect.

## What "who can reach" means

Marmot works it out from your settings in Cloudflare and never visits a name. When it can't be sure, it gives the more open answer or "unknown".

- A DNS record that isn't proxied leads visitors straight to the address, and Access can't stop them. Whether something answers there depends on your router.
- A proxied record hides an address and Access guards its name, but someone who knows the address can still go around both. Let only Cloudflare in at your router or server, or use a tunnel.
- An Access policy keeps strangers out only when it names people, accounts, groups at a sign-in provider, service tokens or a small range of addresses. One for a country, a sign-in method or an email ending such as `gmail.com` lets in anyone who meets it.
- A wildcard such as `*.example.com` in Access covers one level of names. A wildcard DNS record answers for deeper ones too, such as `a.b.example.com`, so it is shown as open in part.
- Marmot can't see inside an IP list or a device check, and into a rule group only with the permission above, and it doesn't know who can get an address at a mail domain that isn't one of yours. A policy that rests on one of these is shown as "unknown".

When you ask what is open, names that start with an underscore are listed apart and not counted, such as those of mail providers and certificates. One that leads to an address or a tunnel counts as any other.

Marmot doesn't read load balancers, Workers, Pages or other Cloudflare products, so names that only they serve don't appear. A load balancer takes the place of the DNS record of the same name, so check yourself who can reach the names you use one for. For the same reason Marmot never says that nobody can reach a name: one with no record or no service behind it is shown as "unknown". "Only your own network" means a private address that isn't proxied.

## Tunnels set up on their machine

If a tunnel is configured in a file next to `cloudflared`, Cloudflare doesn't know where it leads. Marmot then shows the tunnel and the DNS records that point at it, but not the services. Cloudflare also doesn't say which machine runs a tunnel, so a service is shown as the address the tunnel uses for it and isn't linked to a container or server.

## What Marmot leaves out

Marmot doesn't read or keep the tokens tunnels run with, the secrets of applications or passwords in a service's address. The people an Access policy names and the notes on DNS records are left out as well. An Access policy is shown with its name and the kinds of conditions it has.

TXT records and other records that lead nowhere are left out, because they often hold verification codes. So are Access applications for other companies' services and bookmarks.

## Naming

All DNS records of one name and type are one asset. Names with other letters than a to z are shown in the form DNS uses, such as `xn--bcher-kva.example.com`, and you can ask for them either way. A tunnel and an Access application are named by their ID, so they stay the same asset when you rename them.
