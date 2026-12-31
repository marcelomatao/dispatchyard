# Settings

*Made from the code by `go run ./scripts/docsite -reference`. Do not edit it here.*

A broker reads its settings from the JSON file that `dispatchyard server --config FILE` names. Each can
also come from the environment, where it wins over the file: `DISPATCHYARD_` and the setting's name in
capitals, such as `DISPATCHYARD_LISTEN`. In local mode `dispatchyard up` keeps the file for you. The
[Helm chart](../../deploy/helm/README.md) writes it from its values.

At the start the broker checks them all, says everything that is wrong at once, and does not run with a
setting that would weaken security.

## `mode`

`mode` is "local" or "cluster".

## `data_dir`

`data_dir` is the folder that holds the SQLite log in local mode.

## `customer`

`customer` is the id of the one customer of local mode, "local" when
empty. It is fixed once the log has events: everything in the log is
bound to it. Choose one no other install uses if the log may move to
a cluster one day.

## `postgres_dsn`

`postgres_dsn` is the Postgres connection string in cluster mode, of the
app role: the role that may only read and append to the log, bound by
its row-level security. The broker refuses to run as the role that
owns the tables, a superuser or a role that bypasses row-level
security. The owner role sets up the tables first.

## `postgres_schema`

`postgres_schema` is the schema the log's tables are in, a lower-case
Postgres name.

## `master_key_file`

`master_key_file` is the file of the master key that wraps the customers'
keys blockers are sealed with, in cluster mode: 32 raw bytes,
readable by its owner only. The broker does not make one: losing it
makes every sealed field unreadable, so it is made and kept by the
operator, such as with `head -c 32 /dev/urandom`.

## `answer_key_file`

`answer_key_file` is the file of the key the broker signs answers with
in cluster mode: a raw 32-byte Ed25519 seed, readable by its owner
only. The broker does not make one: every broker of the cluster
signs with the same key, which clients trust by its id, so a broker
that made its own would sign answers no client accepts. It is made
and kept by the operator, as the master key is, such as with
`head -c 32 /dev/urandom > answer.key && chmod 600 answer.key`, and
given to every broker of the cluster.

## `keys_dir`

`keys_dir` is the folder of the customers' wrapped keys in cluster mode,
made for its owner only when missing. It must persist across
restarts, and every broker of the cluster must use the same folder,
such as on a volume they all mount: a customer's key is made once, by
a link that fails when another broker made it first, and every broker
reads it from there.

## `checkpoint_key_file`

`checkpoint_key_file` is the private key file the broker signs
checkpoints of every customer's log with in cluster mode, ID.key, as
`dispatchyard keys checkpoint --out ID.key` makes it, readable by its
owner only; ID is the key's id, and the public key, ID.pub, beside
it, is what `dispatchyard log verify --checkpoint-key` trusts. The
broker does not make one: whoever checks the log must already trust
its public key, so it is made and kept by the operator.

## `checkpoint_dir`

`checkpoint_dir` is the folder the broker writes the signed checkpoints
to in cluster mode, made for its owner only when missing. It must
persist across restarts. Only the leader writes to it, so brokers may
share it as they share keys_dir. A
checkpoint counts for as long as whoever can change the log cannot
change it, so it belongs on storage the database's owner cannot reach.

## `listen`

`listen` is the host:port the broker serves on in cluster mode.

## `tls_cert_file`, `tls_key_file`

`tls_cert_file` and `tls_key_file` are the PEM files of the cluster's TLS
certificate and its private key.

## `metrics_listen`

`metrics_listen` is the host:port to serve the Prometheus metrics page on
in cluster mode, /metrics, over plain HTTP, such as ":9090". The page
names no customer, agent or person, and asks for no sign-in, so let
only your monitoring reach the port. Empty serves none. Local mode has
a page of its own, on this machine alone.

## `oidc_issuer`, `oidc_client_id`

`oidc_issuer` is the https URL of the OpenID Connect provider people sign
in with in cluster mode, and `oidc_client_id` the broker's client id there.

## `oidc_groups_scope`

`oidc_groups_scope`, when set, is one more scope a sign-in asks the
provider for, which it needs before it sends the groups claim the
roles are mapped from, such as "groups" for Dex. It is empty by
default, which asks for none, since some providers refuse a scope
they do not know.

## `mcp_resource`, `agent_auth_servers`, `agents_file`

`mcp_resource` is the canonical https URL of the broker's MCP endpoint in
cluster mode: the resource agents' access tokens must name in their
audience (RFC 8707). `agent_auth_servers` lists, separated by spaces, the
issuer URLs of the OAuth authorization servers that issue those
tokens. `agents_file` is the JSON file of registered agents (see
LoadAgents). Cluster mode needs all three: it serves the MCP endpoint
to agents over HTTPS, at `mcp_resource`'s path.

## `public_url`

`public_url` is the https address people reach the broker at in cluster
mode, such as https://dispatchyard.example.com. Sign-in sends them back
to its /auth/callback, so it is the redirect URL to register with the
provider. It has no path: the session cookie is bound to the whole site.

## `oidc_client_secret_file`, `oidc_client_secret`

`oidc_client_secret_file` is a file holding the broker's client secret at
the provider, readable by its owner only. The secret may come from
DISPATCHYARD_OIDC_CLIENT_SECRET instead, but never from the settings
file, which is often less guarded. Load reads the file into
`oidc_client_secret`.

## `roles_file`

`roles_file` is the JSON file that maps the sign-in provider's groups to
roles in cluster mode. It is required there: without
it no one signed in could do anything.

## `lease_policy_file`

`lease_policy_file` is the JSON file of what admission decides by: the
floors of each kind of step, the bands of a machine's use and how
many leases may hold room at once. Empty keeps
the defaults, in either mode.

## `checkpoint_copy_file`

`checkpoint_copy_file` is the JSON file of the object store bucket the
signed checkpoints are also copied to, each locked so that no one can
overwrite or delete it before its lock ends.
Empty copies them nowhere.

## `machine_listen`, `machine_ca_cert_file`, `machine_ca_key_file`

`machine_listen` is the host:port the broker serves machines on in
cluster mode, over TLS 1.3 with the cluster's certificate: node
agents join there with a one-time code and then use their own
certificates. `machine_ca_cert_file` and `machine_ca_key_file` are the PEM
files of the CA that issues those certificates, as `dispatchyard
keys machine-ca` makes them, the key readable by its owner only. Set
all three, or none, and no machine can join.

## `machine_clusters_file`

`machine_clusters_file` is the JSON file of the Kubernetes clusters whose
nodes join with their agents' service account tokens, with no join
code. It needs the three settings above. Empty lists none.

## `plugins_file`, `plugins_dir`

`plugins_file` is the JSON file of the plugins an admin approved: the
publishers whose signatures count, and each plugin's program and
grants (see plugins.LoadApprovals). Empty starts no plugin.
`plugins_dir` is where each started plugin gets a directory of its
own, which must allow running programs; empty uses the system's
directory for temporary files.

## `plugins_sandbox`

`plugins_sandbox` is how each plugin is kept to what it needs:
"landlock", the default, runs it in a Landlock sandbox, which needs
Linux 5.13 or later with Landlock on; "none" runs it as the broker's
user with no sandbox, able to read every file the broker can.

## `vault_plugin`

`vault_plugin` is the name, in plugins_file, of the vault plugin the
broker takes its own secrets from in cluster mode: the key it signs
answers with, secret "answer_key" (its 32-byte seed in base64), when
answer_key_file is not set, and the database password, secret
"postgres_password", when postgres_dsn holds none.

## `vault_address`

`vault_address` is the vault's address as steps reach it, where
dispatchyard exec trades a model call's wrapped key for the key:
https, or http on a loopback address only. With vault_plugin set
and no vault_address, the broker asks for no keys: a step gets its
own from the vault, or starts with none.

## `notifier_plugin`

`notifier_plugin` is the name, in plugins_file, of the notifier plugin
that tells people of each blocker only a person may answer, in
either mode; empty tells no one but the board.

## `model_accounts_plugin`

`model_accounts_plugin` is the name, in plugins_file, of the model-account
plugin that calls models for the broker, in either mode, and says what
is left of its accounts' quotas; empty calls none.

## `judgment_model`, `judgment_top_model`, `judgment_calls_an_hour`

`judgment_model` turns on the judgment agent, in either mode: the model
that answers the blockers of levels A and B that no rule covers, as
"account/model", with an account and a model of the model-account
plugin. `judgment_top_model`, written the same way, is asked what the first
is not sure of; empty asks no second one. `judgment_calls_an_hour` is the
most model calls it makes for a customer in an hour, 2 to 10000; empty
means 60.

## `policy_plugins`

`policy_plugins` names, in either mode, the plugin that decides by the
policies of each language: "language=plugin" pairs, by commas, such as
"cedar=cedar", each plugin one that plugins_file approves, of kind
policy. Without a language's, no rule with such a policy can be put
in, and none answers.

## `agent_protocols`

`agent_protocols` names, in either mode, the agents that do not speak MCP
and the plugin that speaks for each: "customer/agent=plugin" pairs, by
commas, each plugin one that plugins_file approves, of kind
agent_protocol. What such an agent waits for a person to answer is raised
as its blocker. A plugin speaks for no agent that is not named here.

## `runners`

`runners` names, in cluster mode, the machines whose steps a runner
plugin runs, with no node agent there: "customer/machine=plugin"
pairs, by commas, each plugin one that plugins_file approves, of
kind runner. An agent's dispatchyard exec sends such a machine's
step to the broker, which runs it through that plugin, for that
customer's leases only.
