# Many customers on one broker

One broker can serve many customers. A customer is whoever must not see the others'
work: a company you run agents for, or a team of your own. This page says what is kept
apart, how to say who may see what, and when a customer should have a broker of its own.

## What is kept apart

A customer's id is 1 to 63 lower-case letters, digits and hyphens, starting with a letter and not
ending with a hyphen. The files that name customers are refused with any other.

Each customer has a log of its own, and everything the broker knows is read from that log:
agents, blockers, answers, leases, machines, rules and what was learned. The texts in it are
sealed with a key of the customer's own. An agent belongs to the one customer that the agents
file gives it, and a machine to the one whose code it joined with. A person sees the customers
that their roles count for.

## Say who may see what

By default a role in the roles file counts for every customer. Give an entry `customers`, and
its roles count for those alone:

```json
{
  "groups": [
    {"group": "dy-admins", "roles": ["admin"]},
    {"group": "dy-support", "roles": ["viewer"]},
    {"group": "acme-leads", "roles": ["operator"], "max_level": "D", "customers": ["acme"]},
    {"group": "partner-audit", "roles": ["auditor"], "customers": ["acme", "globex"]}
  ]
}
```

A person in `acme-leads` answers acme's blockers, on the board and through the admin API. For any
other customer the broker refuses them, whether it exists or not, and the board and
`dispatchyard customers list` show them acme alone. Someone in several groups holds, for each
customer, what all of them give there.

When `customers` is given, it names one or more: the broker does not start with an empty list or
`null` there. Only an admin of every customer may create one.

In the Helm chart, the same entries go in `roles.groups`.

## Set limits for one customer

The limits on leases in the lease policy file are the same for every customer. To give one its own,
name it under `customers`, with the limits that differ:

```json
{
  "leases_per_agent": 4,
  "leases_per_customer": 32,
  "customers": {
    "acme": {"leases_per_customer": 80, "queued_per_customer": 500}
  }
}
```

Others keep what the file says for all.

## Keep the rest apart too

| Thing | How it is kept to one customer |
|---|---|
| Model accounts | name the account `acme/claude`, and only acme uses it ([model accounts](model-accounts.md)) |
| Runners' machines | a machine named `acme/builder-1` in the runner's grants is acme's alone ([steps through the broker](runners.md)) |
| Slack | give each customer its channel: `acme=C0123ABCD, globex=C0456EFGH` ([Slack](slack.md)) |
| Limits on model calls by the judgment agent | counted for each customer apart ([the judgment agent](judgment.md)) |

## What they still share

Customers on one broker share its process, its database, its master key, its plugins and the people who
run it. An admin of the installation can change who sees what. Customers also share its speed: a very busy one can slow
the others.

## Give a large customer its own broker

Do this when a customer must not share the things above, needs its own place or its own upgrade days, or
is so busy that it slows the others.

1. Install a second broker, in a namespace of its own, with its own database, its own master key and
   answer key, its own address and its own sign-in client. With the Helm chart that is a second release
   with its own values file:

   ```
   helm install acme deploy/helm/dispatchyard --namespace acme --values acme.yaml
   ```

   In its roles file, leave `customers` out: the broker has one customer.
2. Stop acme's agents and let their steps finish.
3. Move acme's log from the shared broker, as [Moving to a cluster](moving.md) describes. The
   export reads a cluster's log too:

   ```
   dispatchyard log export --config shared.json --customer acme --out acme.log --key-out acme.key
   dispatchyard log import --config acme.json --customer acme --in acme.log --key acme.key
   ```

4. Register acme's agents with the new broker, join its machines there and start them again.
5. Take acme's agents out of the shared broker's agents file. Its copy of the log stays readable there
   until you remove it, which makes it unreadable for good. Do that only once the new broker has run
   well ([Removing data](removing.md)). It asks for the customer's id once more:

   ```
   dispatchyard log remove --config shared.json --customer acme --everything --by ana
   ```

To run many small customers and a few large ones, keep the small ones together and move one out when it
grows.
