# Joining machines

In cluster mode, each machine that runs steps has a node agent. A machine
joins a customer with a one-time code and then holds a short-lived
certificate of its own, which names it and which it renews by itself. No
password is copied to the machine.

## Set up the brokers once

Make the certificate authority that issues the machines' certificates:

```sh
dispatchyard keys machine-ca --trust-domain dy.example.com --out /etc/dispatchyard
```

It writes `machine-ca.crt` and `machine-ca.key`, the key readable by its
owner only, and refuses to replace either: a new CA ends every machine's
certificate. Give both files to every broker of the cluster and add to
their settings:

```json
{
  "machine_listen": ":8444",
  "machine_ca_cert_file": "/etc/dispatchyard/machine-ca.crt",
  "machine_ca_key_file": "/etc/dispatchyard/machine-ca.key"
}
```

The brokers serve machines on `machine_listen`, over TLS 1.3 with the
cluster's certificate. Without these settings no machine can join.

## Join a machine

1. An admin opens **Join a machine** on the board, at
   `/board/machines/join?customer=CUSTOMER`, names the machine and makes a
   code. The code works once, for ten minutes, and the page shows it only
   once. The log keeps only its SHA-256.
2. On the machine, run the command the page shows, with the brokers'
   machines' address:

   ```sh
   dispatchyard node join --broker https://dy.example.com:8444 --code CODE
   ```

   Add `--broker-ca FILE` when the cluster's TLS certificate is not issued
   by a CA the machine already trusts.

The machine makes its own key, and the key never leaves it. Its identity
is kept in `/var/lib/dispatchyard/node` (`--dir`), for its owner only. Its
SPIFFE ID is `spiffe://TRUST-DOMAIN/customer/CUSTOMER/machine/MACHINE`.

## Run the node agent

Once the machine has joined, run the node agent on it, as a service that
restarts when it stops:

```sh
dispatchyard node --broker https://dy.example.com:8444
```

Every fifteen seconds (`--every`) it measures the machine's memory, its
disk (the file system at `--disk`, `/` by default), its processor and,
when `nvidia-smi` is on the PATH, its NVIDIA cards, and reports them with
the machine's certificate. The brokers record each report as the room of
the machine the certificate names, never a name the report gives, and
the board's Machines page shows it as it arrives. It measures on Linux
only for now.

The node agent runs nothing and stops nothing on anyone's behalf.

## Renewal

A certificate lasts an hour. The running node agent renews it with the
certificate itself, over mutual TLS, two thirds into its life, with a new
key each time. Only the machine's latest certificate renews. If the
brokers cannot be reached until the certificate expires, the node agent
exits with an error and the machine joins again with a new code.
