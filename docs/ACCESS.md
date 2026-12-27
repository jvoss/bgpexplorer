# Access

Everything needs credentials except what an access rule opens for guests. The
web interface has no way in that the API does not have.

| Role | Can do |
| --- | --- |
| Limited | See the global table, VRFs and history that an access rule names |
| Viewer | See everything about routes |
| Operator | Also manage peers, locations, VRFs, AS names, monitors and alert rules, and handle anomalies |
| Administrator | Also manage people, access rules, alert receivers and integrations |

## Accounts of its own

Good for the first administrator and for small teams. There is no default password.
Make the first administrator in one of these ways:

- **A command:** `bgpx-server user create NAME admin`, in the container of the
  server. It asks for the password. For a name that exists, it resets the password.
- **A setting:** `BGPX_ADMIN_PASSWORD`, best from a secret, for places where nobody
  can run commands in containers. It counts only while there are no accounts at all,
  so later changes do nothing. Change the password in the web interface.
- **Single sign-on** needs neither: `BGPX_SSO_ADMINS` names the group, see below.

Add everybody else under Administration, People. Passwords are at least 12 characters and stored with
Argon2id. The last local administrator cannot be removed.

## Single sign-on

OpenID Connect, with any provider that supports the authorization code flow:

```sh
BGPX_PUBLIC_URL=https://bgp.example.net
BGPX_OIDC_ISSUER=https://id.example.net/realms/staff
BGPX_OIDC_CLIENT_ID=bgpexplorer
BGPX_OIDC_CLIENT_SECRET_FILE=/run/secrets/oidc
BGPX_OIDC_NAME='Example ID'          # the text on the button
BGPX_SSO_ADMINS=noc-leads            # groups
```

Register `https://bgp.example.net/api/v1/auth/sso/callback` as redirect address.
Groups come from the claim `groups`, or the one in `BGPX_OIDC_GROUPS_CLAIM`.
Somebody whose groups match nothing is turned away.

Set `BGPX_SSO_ADMINS` for the first access. Everything else can then be done
with access rules in the web interface.

- **Microsoft Entra ID** leaves out groups for people who have many of them.
  Send only the groups assigned to the application, or use app roles and set
  `BGPX_OIDC_GROUPS_CLAIM=roles`.
- **SAML** works through a bridge such as Keycloak, or through a proxy that
  signs people in and sets headers: `BGPX_PROXY_AUTH_USER_HEADER`,
  `BGPX_PROXY_AUTH_GROUPS_HEADER` and `BGPX_PROXY_AUTH_FROM`. Headers from any
  other address are ignored. Make sure that nobody can reach the server from
  that address without going through the proxy.
- **Turning passwords off** is up to you. It does not happen by itself, because a
  local administrator is the way in when the provider is down or a group was
  renamed. Sign in through the provider as an administrator, and use the switch
  under Administration, People. It signs out everybody who used a password. Their
  API keys keep working.
- **The setting** `BGPX_DISABLE_PASSWORD_LOGIN` goes before the switch: `true`
  turns passwords off, `false` turns them on. If you ever lock yourself out, set
  it to `false` and restart. If nobody knows a password, set one with
  `bgpx-server user create NAME admin`. Then remove the setting, or the switch
  stays locked.

Groups are read at each sign-in. Rules apply at once, also to people who are
signed in.

## Guests and groups

An access rule under Administration, Access rules applies to guests, or to one
or more groups. It gives a role, or limited access: the global table (with or
without private addresses, and only within ranges if you like), chosen VRFs,
searching, history, and what communities mean. If several rules match, the most powerful one counts.

A public looking glass is one rule for guests. A customer portal is one rule for
each customer's group, limited to their VRFs. If your routers keep the internet
in a VRF of its own, open that VRF as well, see below. Guests have limits of their own on
the number of requests, so that they cannot slow the others down.

Know what a limited rule shows and what it does not:

- Every route names the router that has it, with its address and location. With
  the global table, the answer also lists routers that lack the route.
- Of your own AS names, only those marked as your own networks are shown. Names
  and notes that you gave to customers stay inside. Suggestions while typing
  follow this too, and name only VRFs that the rule opens.
- What communities mean is hidden unless the rule allows it, because the texts of
  your own list may name customers. With it, anybody the rule applies to can also
  look up the meaning of any community. The well-known ones are always explained.
- A rule names VRFs, and shows what they import at the moment. Operators can
  change the import targets of a VRF, so they can also widen what such a rule
  shows. The audit log records it.

### VRFs that routers report

Over BMP a router also reports VRFs that nobody added here, with or without route
targets. They are on the VRFs page under "Reported by your routers", and closed to
guests. An administrator can open one there:

- Guests can then look up its routes, and do not have to know its name: a search
  without a VRF finds an address that only this VRF has. The limits of their
  access rule count, such as no private addresses and only some ranges.
- It goes by name, on every router that reports a VRF of this name, now or later.
  So a router decides with a name what guests see. The audit log records who
  opened it.
- A VRF for which a router sends only a number that it made up stays closed. The
  number can mean another VRF after a restart.
- Groups with limited access do not get it. Give them VRFs in their own rule.

A VRF that you delete on a router stays on the list as not reported, so that you
notice when it was a mistake. Remove takes it away, and closes it to guests.

Whoever sees the whole global table also sees how many routes change each second,
there and in the VRFs that are open to guests. Changes elsewhere are not counted.

Limits are applied inside every database query rather than to its results, and a
new part of the API stays closed to guests until somebody opens it in the code.

## API keys

```sh
curl -H 'Authorization: Bearer bgpx_…' https://bgp.example.net/api/v1/auth/me
```

- **Personal keys.** Everyone who is signed in can make them on the page under
  their name. A key can do what its owner can do at that moment, never more, and
  can be limited to reading. It stops with the account. A new
  password ends all sessions but not the keys, unless you tick that box.
- **Shared keys** for tools, made by administrators. They have a role and
  belong to nobody.

| Setting | Effect |
| --- | --- |
| `BGPX_API_KEYS_WITHOUT_EXPIRY=true` | Allows keys that never expire. Off by default |
| `BGPX_API_KEYS_PAUSE_DAYS=90` | Personal keys of single sign-on users pause when their owner has not signed in for so long. Off by default |
| `BGPX_DISABLE_PERSONAL_API_KEYS=true` | Only administrators can make keys |

The server learns that somebody left the company only at their next sign-in. If
your identity provider is the only place where you close accounts, use the pause
setting, short-lived keys, or disable the account here as well.

Keys are stored as hashes and cannot make other keys.

## Records

Every sign-in and change is in the audit log for `BGPX_AUDIT_RETENTION_DAYS`.
Single sign-on accounts that nobody used for `BGPX_SSO_FORGET_DAYS` are removed,
except disabled ones and those with a usable API key.
