# The command line

*Made from the code by `go run ./scripts/docsite -reference`. Do not edit it here.*

Everything is one program, `dispatchyard`. Each command prints this help with `--help`.

```
usage: dispatchyard <command> [flags]

Commands:
  up         set up and run a broker for yourself, on this computer
  server     run a broker server
  mcp        serve the broker's MCP tools to an agent on stdin and stdout
  migrate    set up the cluster's Postgres schema, as the role that owns it
  node       run the node agent on this machine
  exec       run a leased step under its lease's memory cap
  ctl        talk to a running broker
  login      sign in to a cluster's broker through its sign-in provider
  blockers   list, show and answer agents' blockers
  agents     list a customer's agents
  customers  create and list customers
  rules      list, propose and confirm the rules that answer blockers
  learned    list what the broker learned from its log, and roll it back
  log        verify that event logs are unbroken hash chains, replay one, and move one
  plugins    make a publisher's key, and sign and check a plugin
  keys       make the keys a cluster's brokers sign with and issue machines' certificates with
  version    print the version

Run "dispatchyard <command> --help" for a command's flags.
```

## dispatchyard up

```
usage: dispatchyard up [flags]

set up and run a broker for yourself, on this computer.

Flags:
  -customer id
        on the first start, the id of the install's one customer, which can't change later: choose one of your own if you may move to a cluster one day (default local)
  -home folder
        the folder of the broker's log, keys, settings and sockets (default $DISPATCHYARD_HOME, then ~/.dispatchyard)
  -machine name
        the name of this computer in the broker (default its host name)
  -metrics-addr host:port
        loopback host:port for the Prometheus metrics page (default none)
  -version
        print the version and exit
```

## dispatchyard server

```
usage: dispatchyard server [flags]

run a broker server.

Flags:
  -config path
        path of a JSON settings file; with it, or with DISPATCHYARD_MODE set, the settings (and their DISPATCHYARD_ variables) decide the mode. Cluster mode serves on its listen address, over TLS, with sign-in for people
  -customer id
        the id of this install's one customer, fixed once the log has events: choose one that no other install uses if the log may move to a cluster one day (default local). Settings with customer set it too
  -data-dir folder
        folder of the local-mode event log, events.db, where agents' sessions and blockers are recorded, of the keys blockers are sealed with, master.key and keys/, of the key answers are signed with, answer.key, and of the signed checkpoints of the log, checkpoints/, with the key they are signed with, checkpoint.key, whose public half, checkpoint.pub, log verify --checkpoint-key takes; made on the first start for this user only; made with mode 0700 when missing (empty: register, heartbeat, raise_blocker and wait_for_answer are not available). Settings with data_dir set it too
  -grpc-addr host:port
        loopback host:port for the gRPC admin API (port 0 picks a free port) (default "127.0.0.1:7070")
  -http-addr host:port
        loopback host:port for the admin API's JSON gateway (port 0 picks a free port) (default "127.0.0.1:7080")
  -machine name
        report this computer's room to the broker as the machine of this name, and let dispatchyard exec start the steps of leases on it (empty reports none)
  -mcp-socket path
        path of a Unix socket to serve the MCP tools on to agents, over streamable HTTP at /mcp, to this user's own processes only, with the same checks as --socket; agents started as a command reach it through `dispatchyard mcp` (empty serves none)
  -metrics-addr host:port
        loopback host:port for the Prometheus metrics page, /metrics (port 0 picks a free port; empty serves none) (default "127.0.0.1:7090")
  -socket path
        path of a Unix socket to serve the gRPC admin API on as well, to this user's own processes only, who call as the install's operator; the loopback ports answer only Health. Its directory is made with mode 0700 when missing, and refused when other users can reach it (empty serves none)
  -version
        print the version and exit
```

## dispatchyard mcp

```
usage: dispatchyard mcp [flags]

serve the broker's MCP tools to an agent on stdin and stdout.

Flags:
  -socket path
        path of the broker's MCP socket, as given to `dispatchyard server --mcp-socket` (default the one of dispatchyard up); this command speaks MCP on stdin and stdout and passes every call to the broker there
  -version
        print the version and exit
```

## dispatchyard migrate

```
usage: dispatchyard migrate --postgres-schema NAME --app-role NAME [--postgres-dsn-file FILE]

Bring the cluster's Postgres schema to the version this build reads and
writes, and grant the app role what the broker needs: to read and append to
the log, nothing more. Run it before the first start and after an upgrade,
as the role that owns the tables, never as the app role: the broker connects
as the app role, which row-level security binds only while it owns nothing.
The schema must exist and belong to the owner role. Running it again on an
up-to-date schema changes nothing.

The owner's DSN comes from $DISPATCHYARD_POSTGRES_DSN or from the file
--postgres-dsn-file names, readable by its owner only, never from a flag.

Flags:
  -app-role role
        the role the broker connects as, which postgres_dsn names
  -postgres-dsn-file file
        a file holding the owner role's DSN, readable by its owner only
  -postgres-schema schema
        the schema the log's tables are in, as postgres_schema names it
  -version
        print the version and exit
```

## dispatchyard node

```
usage: dispatchyard node [flags]

run the node agent on this machine.

Flags:
  -broker address
        the brokers' machines' address, https://HOST:PORT
  -broker-ca file
        a PEM file of the CA that issued the brokers' TLS certificate; empty trusts the system's
  -cgroup-root folder
        a cgroup v2 folder the agent owns, to cap leased steps in; empty caps none
  -dir folder
        the folder the machine's identity is kept in, as node join saved it (default "/var/lib/dispatchyard/node")
  -disk path
        the file system whose room is the machine's disk, by a path on it (default "/")
  -every duration
        how often to report the machine's room (default 15s)
  -kubernetes-pods folder
        on a Kubernetes node, the cgroup v2 folder of the kubelet's pods, such as /sys/fs/cgroup/kubepods.slice, to hold the leases' pods at their memory in; empty holds none
  -min-cap bytes
        the least memory, in bytes, a step is held at, whatever cap the broker answers (default 67108864)
  -socket path
        the unix socket path dispatchyard exec asks on, with --cgroup-root (default "/run/dispatchyard/node.sock")
  -socket-group group
        the group, by name or id, whose members alone may ask on --socket; empty lets every local user ask
  -steps-namespace namespace
        the namespace the Kubernetes runner runs steps in, whose pods alone the agent holds; needed with --kubernetes-pods
  -version
        print the version and exit
```

## dispatchyard node join

```
usage: dispatchyard node join --broker https://HOST:PORT
                              (--code CODE | --code-file FILE | --token-file FILE)
                              [--dir DIR] [--once]

Join this machine to a customer with the one-time code an admin made on
the board's Join a machine page. It makes a key of its own, trades the
code and the key's request for a certificate that names the machine, and
saves both in DIR, for its owner only. The node agent renews the
certificate by itself from then on. HOST:PORT is the broker's machines'
address, its machine_listen setting. --code-file reads the code from a
file, such as a Secret's on Kubernetes, so it is in no command line, and
--once does nothing when DIR already holds an identity, so the join can
run each time a node agent's pod starts.

On a Kubernetes cluster the brokers list in their machine_clusters_file,
--token-file joins with no code: the file holds the service account token
the cluster issued for the node agent's pod, which names the node. With
--once it then also replaces an identity that expired.

Flags:
  -broker address
        the broker's machines' address, https://HOST:PORT
  -broker-ca file
        a PEM file of the CA that issued the broker's TLS certificate; empty trusts the system's
  -code code
        the one-time join code
  -code-file file
        a file holding the one-time join code, in place of --code
  -dir folder
        the folder the machine's identity is kept in (default "/var/lib/dispatchyard/node")
  -once
        do nothing if --dir already holds a machine's identity
  -token-file file
        a file holding the pod's service account token, issued for the brokers, in place of a code
```

## dispatchyard exec

```
usage: dispatchyard exec --lease ID [--socket PATH] -- COMMAND [ARGS...]
       dispatchyard exec --lease ID (--broker-socket PATH | --broker URL --token-file PATH)
                         [--key-env NAME=FIELD]... -- COMMAND [ARGS...]

Run a leased step. For a lease that holds a machine, it asks the node
agent on this machine, on its socket, to cap this process under lease ID,
which must be granted on this machine, then becomes COMMAND: the step and
all it starts are held at the cap, and the agent records the most memory
they used once they end. Without the cap, nothing runs.

For a model call's lease, which holds a model account, give the broker
instead, which starts the lease, and --vault: this command gets a key for
the account from the vault itself, signed in as the agent, and puts it in
COMMAND's environment, as DISPATCHYARD_KEY_ and each of the key's fields
in capitals, or as each NAME that --key-env gives. The broker is told only
the key's id, to revoke it once the lease is released: a broker that
someone took over cannot get it. Without the key, nothing runs.

Without --vault, a broker with a vault may offer a wrapped key instead,
which this command trades at the vault for the key. It takes one from a
local broker, and from a cluster's only with --key-from-broker, since a
broker that someone took over could trade it first or choose another.

A lease that request_lease gave a start token starts only with it: put
it in DISPATCHYARD_START_TOKEN, where this command reads it, shows it to
the node agent and takes it out of COMMAND's environment.

With a broker, a lease that holds a machine with no node agent of its
own, which the broker's settings name under runners, runs there
instead: the broker runs COMMAND on that machine through its runner,
under the cap, and this command writes what the step writes and exits
with its code, or 128 and the number of the signal that ended it.
COMMAND need not be on this machine. Interrupting this command stops
the step. A runner that trusts only its customers' keys runs COMMAND only
when --step-key signs it with one of them.

On the computer of a broker that dispatchyard up runs, no flag but
--lease is needed: that broker starts the lease. The step is held at the
lease's memory where the system can do so for a user, which is Linux with
systemd; elsewhere it runs unheld, and this command says so.

Flags:
  -broker URL
        a cluster's broker, as an https URL, to start a model call
  -broker-socket path
        a local broker's MCP socket path, to start a model call
  -ca-file file
        the PEM file of the CA that issued --broker's certificate, if not the system's
  -key-env field
        put the key's field in variable NAME, as NAME=FIELD; may be repeated
  -key-from-broker
        take a model call's key that --broker passes on, instead of getting it with --vault
  -lease id
        the id of the step's lease, granted on this machine
  -socket path
        the node agent's socket path (default "/run/dispatchyard/node.sock")
  -step-key file
        the private key file to sign a step with that a runner runs, as dispatchyard keys step makes it
  -token-file file
        the file with the agent's access token for --broker
  -vault URL
        get a model call's key from the OpenBao at this https URL, signed in as the agent
  -vault-key path
        the path that makes the account's keys at --vault, such as openai/creds/step
  -vault-mount path
        where --vault's JWT sign-in is mounted, a path under auth/ (default "jwt")
  -vault-role role
        the role to sign in to --vault with (default "dispatchyard-step")
  -vault-token-file file
        the file with the agent's token for --vault, one the broker never gets
```

## dispatchyard login

```
usage: dispatchyard login [flags]

sign in to a cluster's broker through its sign-in provider.

Flags:
  -broker URL
        the broker's https URL, kept with the sign-in for the commands that call it
  -client-id id
        the id of the public client to sign in with: the broker's own, since it takes only ID tokens issued for it, set at the provider to allow redirects to any loopback port
  -fresh
        sign in again now, even when the provider remembers you: answering a blocker of level C or D needs a sign-in within the last ten minutes
  -issuer URL
        the people's sign-in provider's https issuer URL
  -scope scope
        one more scope to ask for, such as groups for Dex; may be repeated
  -timeout duration
        how long to wait for the sign-in (default 5m0s)
  -version
        print the version and exit
```

## dispatchyard ctl

```
usage: dispatchyard ctl [flags] <command> [flags]

Commands:
  log verify   check that event logs are unbroken hash chains

Run "dispatchyard ctl <command> --help" for a command's flags.

Flags:
  -version
        print the version and exit
```

## dispatchyard blockers list

```
usage: dispatchyard blockers list [flags] 

list a customer's blockers, the soonest deadline first.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -level levels
        only blockers at these levels, such as C,D (default: every level)
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -state states
        only blockers in these states: open, answered, past-deadline, or all (default "open")
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard blockers show

```
usage: dispatchyard blockers show [flags] ID

show one blocker, its question and its answer.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard blockers answer

```
usage: dispatchyard blockers answer [flags] ID

answer a blocker as yourself, with one of its options or with text.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -note string
        why, kept sealed with the answer; it is not signed
  -option number
        the number of the option to answer with, as blockers show lists them
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -text text
        the text to answer with, for a blocker that offers no options
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -ttl duration
        how long the answer holds (default: the broker's, a day; a week at most)
```

## dispatchyard blockers overrule

```
usage: dispatchyard blockers overrule [flags] ID

put your answer in place of the one a blocker has.

Flags:
  -answer mark
        the mark of the answer to overrule, as blockers show prints it
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -note string
        why, kept sealed with the answer; it is not signed
  -option number
        the number of the option to answer with, as blockers show lists them
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -text text
        the text to answer with, for a blocker that offers no options
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -ttl duration
        how long the answer holds (default: the broker's, a day; a week at most)
```

## dispatchyard agents list

```
usage: dispatchyard agents list [flags] 

list a customer's agents and their live and stale sessions.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard customers list

```
usage: dispatchyard customers list [flags] 

list the customers.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard customers create

```
usage: dispatchyard customers create [flags] NAME

create a customer, with its own key and its own log (admins only).

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard rules list

```
usage: dispatchyard rules list [flags] 

list a customer's rules: in force, waiting for a person, and stopped.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard rules show

```
usage: dispatchyard rules show [flags] ID

show what each version of one rule says.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard rules propose

```
usage: dispatchyard rules propose [flags] FILE

propose the rules of a rule file (- is stdin); they answer nothing until confirmed.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard rules confirm

```
usage: dispatchyard rules confirm [flags] ID

put the version that waits in force, as yourself (operators only).

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -version number
        the number of the version you read, as rules list shows it (required)
```

## dispatchyard rules reject

```
usage: dispatchyard rules reject [flags] ID

drop the version that waits.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -version number
        the number of the version you read, as rules list shows it (required)
```

## dispatchyard rules rollback

```
usage: dispatchyard rules rollback [flags] ID

put the version before the last one back in force (operators only).

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -version number
        the number of the version you read, as rules list shows it (required)
```

## dispatchyard rules remove

```
usage: dispatchyard rules remove [flags] ID

end the rule that is in force or stopped.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -version number
        the number of the version you read, as rules list shows it (required)
```

## dispatchyard learned list

```
usage: dispatchyard learned list [flags] 

list what the broker learned from a customer's log.

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
```

## dispatchyard learned rollback

```
usage: dispatchyard learned rollback [flags] 

put the version before the one in force back, or none (admins only).

Flags:
  -broker URL
        a cluster broker's https URL, called with the sign-in of dispatchyard login (default, when neither variable of --socket is set: the broker login was given)
  -customer id
        the customer id (default: the install's own over a local socket)
  -json
        print the admin API's JSON instead of text
  -loop loop
        the loop that learned the value, as learned list shows it (required)
  -of words
        what the value is about, as learned list shows it: once for each of its words
  -socket path
        path of a local broker's admin socket (default $DISPATCHYARD_SOCKET, then the one that dispatchyard up runs from $DISPATCHYARD_HOME, then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)
  -timeout duration
        how long to wait for the broker (default 1m0s)
  -version number
        the number of the version in force, as learned list shows it (required)
```

## dispatchyard log verify

```
usage: dispatchyard log verify (--sqlite FILE | --postgres-schema NAME) (--customer ID | --all) [flags]

Check that a customer's event log is one unbroken hash chain, and name the
first event where it breaks. Exit status: 0 when every log checked is sound,
1 when one is broken or could not be read, 2 for a usage error.

For Postgres, the DSN comes from $DISPATCHYARD_POSTGRES_DSN or from the file
--postgres-dsn-file names, never from a flag. Connect as the app role.
--all needs --sqlite: the Postgres app role cannot see every customer.

With --checkpoints, the log is also checked against its signed checkpoints,
which catches a changed and resealed last event and events dropped from the
end; each --checkpoint-key names a trusted public key file, ID.pub.

Flags:
  -all
        verify every customer in the log
  -checkpoint-key file
        a trusted checkpoint public key file ID.pub; may be repeated
  -checkpoints folder
        the checkpoint folder
  -customer id
        the customer id whose log to read
  -postgres-dsn-file file
        a file holding the Postgres DSN, readable by its owner only
  -postgres-schema schema
        the cluster-mode Postgres schema
  -sqlite file
        the local-mode log file
```

## dispatchyard log export

```
usage: dispatchyard log export (--data-dir DIR | --config FILE) --out FILE --key-out FILE [flags]

Write a customer's log, with its hash chain, and the key its private fields are
sealed with, for another broker to take in with log import. Stop the broker
first: what it records meanwhile stays behind.

It makes two files, readable by you only. Send them by two ways: whoever has
both can read everything in the log. Delete the key file once the import is done.

Flags:
  -config file
        the cluster-mode broker's settings file; DISPATCHYARD_ variables count too
  -customer id
        the customer id (default: the only one in the log)
  -data-dir folder
        the local-mode broker's data folder
  -key-out file
        the file to write the transfer key to; it must not exist
  -out file
        the file to write the log to; it must not exist
```

## dispatchyard log import

```
usage: dispatchyard log import (--config FILE | --data-dir DIR) --customer ID --in FILE --key FILE

Take in a log that log export wrote, under the same customer id. The customer
must have no log here yet, so import it before anyone uses the id here. The whole
file is checked before anything changes, and it goes in whole or not at all.

Flags:
  -config file
        the cluster-mode broker's settings file; DISPATCHYARD_ variables count too
  -customer id
        the id of the customer whose log it is
  -data-dir folder
        the local-mode broker's data folder
  -in file
        the file that log export wrote the log to
  -key file
        the file that log export wrote the transfer key to
```

## dispatchyard log replay

```
usage: dispatchyard log replay (--sqlite FILE | --postgres-schema NAME) --customer ID [flags]

Run the learning loops over a customer's recorded log, as if they had run while
it was written, and compare what they would have chosen with the fixed values.
Read the report before you let the broker use what it learned. It changes
nothing in the log. A SQLite file is copied to the temporary folder first, and
the copy is removed at the end, so the broker may go on running.

For Postgres, the DSN comes from $DISPATCHYARD_POSTGRES_DSN or from the file
--postgres-dsn-file names, never from a flag. Connect as the app role.

Flags:
  -customer id
        the customer id whose log to read
  -lease-policy file
        the lease policy file to compare with, as the broker's lease_policy_file
  -postgres-dsn-file file
        a file holding the Postgres DSN, readable by its owner only
  -postgres-schema schema
        the cluster-mode Postgres schema
  -sqlite file
        the local-mode log file
```

## dispatchyard log remove

```
usage: dispatchyard log remove (--config FILE | --data-dir DIR) --customer ID (--record ID | --everything) --by NAME

Make the text of one record, or every text of a customer, unreadable for good.
A record is a blocker with its answers (blk_...), a rule with its versions
(rul_...) or one version of the notes for the judgment agent (notes-N).

The log keeps its events and its hash chain. The key that opens the text is
destroyed, and the log says what was removed and the name given with --by, as given.
Nobody can undo it, so --everything asks for the customer's id once more, or takes it
from --confirm. Backups of the keys made before still open the text, so delete them too.

Flags:
  -by name
        the name of who removes it, for the log
  -config file
        the cluster-mode broker's settings file; DISPATCHYARD_ variables count too
  -confirm id
        the customer's id once more, for --everything to ask nothing
  -customer id
        the customer id whose text to remove
  -data-dir folder
        the local-mode broker's data folder
  -everything
        remove every text of the customer, who can have no new one
  -record id
        the record's id, as the board and dispatchyard blockers list it
```

## dispatchyard plugins keygen

```
usage: dispatchyard plugins keygen --out DIR/NAME.key
       dispatchyard plugins sign --key FILE [--manifest FILE] [--out FILE] PROGRAM
       dispatchyard plugins verify --publisher-key FILE PROGRAM
       dispatchyard plugins serve --plugins-file FILE --name NAME --socket PATH

keygen makes a publisher's key pair: the private key in NAME.key, readable
by its owner only, and the public key in NAME.pub beside it. It prints the
publishers entry for a plugins file and the key's fingerprint; compare the
fingerprint with the admin's before they trust it.

sign signs PROGRAM with the manifest beside it, PROGRAM.manifest.json, or
the one --manifest names, and writes PROGRAM.sig, or the file --out names.
Ship the manifest beside the program under that name, byte for byte.

verify checks PROGRAM, its manifest and its signature, beside it, against a
publisher's public key, as the broker will, and prints what it needs.

serve checks and starts one approved plugin away from its broker, as in a
container of its own, and serves it on a unix socket. The broker's own
plugins file then names that socket and holds none of the plugin's grants.

Flags of keygen:
  -out file
        the private key file to write, DIR/NAME.key; NAME.pub goes beside it
```

## dispatchyard plugins sign

```
usage: dispatchyard plugins keygen --out DIR/NAME.key
       dispatchyard plugins sign --key FILE [--manifest FILE] [--out FILE] PROGRAM
       dispatchyard plugins verify --publisher-key FILE PROGRAM
       dispatchyard plugins serve --plugins-file FILE --name NAME --socket PATH

keygen makes a publisher's key pair: the private key in NAME.key, readable
by its owner only, and the public key in NAME.pub beside it. It prints the
publishers entry for a plugins file and the key's fingerprint; compare the
fingerprint with the admin's before they trust it.

sign signs PROGRAM with the manifest beside it, PROGRAM.manifest.json, or
the one --manifest names, and writes PROGRAM.sig, or the file --out names.
Ship the manifest beside the program under that name, byte for byte.

verify checks PROGRAM, its manifest and its signature, beside it, against a
publisher's public key, as the broker will, and prints what it needs.

serve checks and starts one approved plugin away from its broker, as in a
container of its own, and serves it on a unix socket. The broker's own
plugins file then names that socket and holds none of the plugin's grants.

Flags of sign:
  -key file
        the publisher's private key file, from plugins keygen
  -manifest file
        the manifest file; PROGRAM.manifest.json if empty
  -out file
        the signature file to write; PROGRAM.sig if empty
```

## dispatchyard plugins verify

```
usage: dispatchyard plugins keygen --out DIR/NAME.key
       dispatchyard plugins sign --key FILE [--manifest FILE] [--out FILE] PROGRAM
       dispatchyard plugins verify --publisher-key FILE PROGRAM
       dispatchyard plugins serve --plugins-file FILE --name NAME --socket PATH

keygen makes a publisher's key pair: the private key in NAME.key, readable
by its owner only, and the public key in NAME.pub beside it. It prints the
publishers entry for a plugins file and the key's fingerprint; compare the
fingerprint with the admin's before they trust it.

sign signs PROGRAM with the manifest beside it, PROGRAM.manifest.json, or
the one --manifest names, and writes PROGRAM.sig, or the file --out names.
Ship the manifest beside the program under that name, byte for byte.

verify checks PROGRAM, its manifest and its signature, beside it, against a
publisher's public key, as the broker will, and prints what it needs.

serve checks and starts one approved plugin away from its broker, as in a
container of its own, and serves it on a unix socket. The broker's own
plugins file then names that socket and holds none of the plugin's grants.

Flags of verify:
  -publisher-key file
        the publisher's public key file, NAME.pub
```

## dispatchyard plugins serve

```
usage: dispatchyard plugins keygen --out DIR/NAME.key
       dispatchyard plugins sign --key FILE [--manifest FILE] [--out FILE] PROGRAM
       dispatchyard plugins verify --publisher-key FILE PROGRAM
       dispatchyard plugins serve --plugins-file FILE --name NAME --socket PATH

keygen makes a publisher's key pair: the private key in NAME.key, readable
by its owner only, and the public key in NAME.pub beside it. It prints the
publishers entry for a plugins file and the key's fingerprint; compare the
fingerprint with the admin's before they trust it.

sign signs PROGRAM with the manifest beside it, PROGRAM.manifest.json, or
the one --manifest names, and writes PROGRAM.sig, or the file --out names.
Ship the manifest beside the program under that name, byte for byte.

verify checks PROGRAM, its manifest and its signature, beside it, against a
publisher's public key, as the broker will, and prints what it needs.

serve checks and starts one approved plugin away from its broker, as in a
container of its own, and serves it on a unix socket. The broker's own
plugins file then names that socket and holds none of the plugin's grants.

Flags of serve:
  -dir folder
        the folder to run it from, which must allow running programs; empty is the system's for temporary files
  -name name
        the plugin's name in it
  -plugins-file file
        the plugins file that approves the plugin, with its grants
  -sandbox string
        landlock, or none to run it unconfined (default "landlock")
  -socket path
        the unix socket to serve it on, an absolute path
```

## dispatchyard keys checkpoint

```
usage: dispatchyard keys checkpoint --out DIR/ID.key

Make a new key for a cluster's brokers to sign checkpoints of the log with.
It writes the private key to ID.key, readable by its owner only, and the
public key to ID.pub beside it, and refuses to replace either. ID is the
key's id, which each checkpoint names. Name ID.key in the setting
checkpoint_key_file, and give ID.pub to whoever checks the log with
dispatchyard log verify --checkpoint-key. Compare the printed fingerprint
with theirs before they trust it.

Flags:
  -out file
        the private key file to write, DIR/ID.key; ID.pub goes beside it
```

## dispatchyard keys machine-ca

```
usage: dispatchyard keys machine-ca --trust-domain NAME --out DIR

Make the certificate authority a cluster's brokers issue machines'
certificates with. It writes DIR/machine-ca.crt and DIR/machine-ca.key,
the key readable by its owner only, and refuses to replace either: a new
CA ends every machine's certificate. Name them in the settings
machine_ca_cert_file and machine_ca_key_file of every broker. Machines'
SPIFFE IDs are spiffe://NAME/customer/CUSTOMER/machine/MACHINE.

Flags:
  -out folder
        the folder to write machine-ca.crt and machine-ca.key in
  -trust-domain name
        the trust name of the machines' SPIFFE IDs, such as dy.example.com
  -years years
        how many years the CA lasts; no machine's certificate outlasts it (default 5)
```

## dispatchyard keys install

```
usage: dispatchyard keys install --from DIR --to DIR

Copy each key file in --from into --to, readable by the user who runs it
only (mode 0400), for a broker that refuses key files others may read.
It is for a Kubernetes init container: a Secret volume's files belong to
root and are readable by all, so the init container, running as the
broker's user, copies them into an in-memory folder the broker reads.

It copies the regular files directly in --from, following links only
inside --from and skipping the names Kubernetes starts with "..". It
refuses a folder, a link out of --from, a file over 64 KiB and a file
that is already in --to, and prints file names only, never their contents.

Flags:
  -from folder
        the folder holding the key files, such as a Secret volume
  -to folder
        the folder to copy them into
```
