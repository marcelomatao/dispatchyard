# Moving from one machine to a cluster

A broker that ran on your own machine can move to a cluster with everything it
recorded: leases, blockers and their answers, rules, and what it learned. The log
arrives as it was, event for event, so its hash chain holds on both sides.

## Name your install first

A log belongs to one customer, and everything in it is bound to that customer's id.
The id is `local` unless you choose another, and it cannot change once the log has
events. In a cluster every customer needs an id of its own, so if your log may move
one day, choose the id on the first start:

```
dispatchyard server --data-dir ~/.dispatchyard --customer shop
```

`customer` in the settings file does the same.

## Move it

1. Stop the local broker. What it records after the export stays behind.
2. Export the log:

   ```
   dispatchyard log export --data-dir ~/.dispatchyard --out shop.log --key-out shop.key
   ```

   This checks the log's hash chain and its signed checkpoints, and writes two files.
   `shop.log` holds the log, with questions, answers and rules still sealed. `shop.key`
   opens them. Send the two by different ways.
3. On a machine that can reach the cluster's Postgres and holds its keys, such as in a
   broker's pod, import it before you register the customer's agents:

   ```
   dispatchyard log import --config dispatchyard.json --customer shop --in shop.log --key shop.key
   ```

   `--customer` must be the customer the file holds, and no one may have used the id in
   the cluster yet. The whole file is checked before anything changes, and the log goes
   in whole or not at all: if the import fails, run it again.
4. Create the customer with `dispatchyard customers create shop`, or add its agents to
   the cluster's agents file.
5. Check that the cluster shows your blockers and rules. Then delete `shop.key`,
   `shop.log`, and the old broker's data folder with its backups. The folder has the log
   and the keys that open it, and so do the two files together, so whoever has either
   can read what you moved. A broker started again on the old folder would also go on
   with a second log of the same customer. To keep the old checkpoints, copy the folder's
   `checkpoints` and the `.pub` files out of it first: they open nothing.

The log then goes on in the cluster, after an event that says where it came from.

## What to know

- **The key goes in last.** An import that fails leaves no events, and no key either
  unless it failed at its very end. If a newer export is then refused because the
  customer has another key here, import the first file, and then
  [remove](removing.md) again what was removed since.
- **Finish open work first.** Agents' sessions do not move with their processes. In
  the cluster the broker marks them stale and takes back what they held.
- **Answers given before the move** are signed with the old broker's key. Let agents
  collect them before you stop it: afterwards they trust the cluster's key.
- **Old checkpoints** stay with the old broker. The export checked the log against
  them, and the cluster signs its own from then on.
- **A customer whose key was destroyed** moves without it, and gets no new one. Records
  that were removed stay removed.
