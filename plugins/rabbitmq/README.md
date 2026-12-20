The RabbitMQ plugin reads the RabbitMQ management HTTP API and catalogues each virtual host, exchange, queue and stream. It links them into lineage:

- Virtual Host CONTAINS each exchange, queue and stream in it.
- Exchange FEEDS each queue and exchange it is bound to. Several routing keys between the same pair make one edge.
- Exchange FEEDS its alternate exchange, which takes the messages it cannot route.
- Queue DLQ its dead letter exchange, from the queue's argument or else its policy.
- A shovel's source FEEDS its destination, and an upstream exchange or queue FEEDS the local one a federation policy applies to.

Each exchange carries its type, durability, auto-delete and internal flags, its arguments and the policy that applies to it. Each queue carries its type (classic, quorum or stream), durability, auto-delete and exclusive flags, its arguments, its policy and operator policy, and the policy keys in force on it. Message counts and rates change all the time, so they are left out of the catalog; the `get_queue_status` tool reads them when you need them.

Each virtual host lists its policies, dynamic shovels and federation upstreams. Credentials and query strings are taken out of every URI first. Shovels and federation upstreams appear only when the shovel and federation plugins are enabled on the broker.

The default exchange, the `amq.*` exchanges and exclusive queues are left out unless `include_builtin_exchanges` or `include_exclusive_queues` is on. The broker's own internal queues are always left out.

## MRNs

| Asset | MRN |
|---|---|
| Virtual Host | `mrn://asset/virtual-host/rabbitmq/<vhost>` |
| Exchange | `mrn://asset/exchange/rabbitmq/<vhost>.<exchange>` |
| Queue | `mrn://asset/queue/rabbitmq/<vhost>.<queue>` |
| Stream | `mrn://asset/stream/rabbitmq/<vhost>.<stream>` |

The default virtual host `/` appears as `-`, so the queue `orders` in it is `mrn://asset/queue/rabbitmq/-.orders`. A name holding a dot is quoted, as in `-."orders.created"`.

## Zones

Each run tells Marmot that the broker's AMQP address belongs to the pipeline's zone. The address is the management URL's host on port 5672, or `amqp_address` when clients reach the broker another way.

A shovel or federation link to another broker names it by AMQP URI. The plugin passes that host and port as a hint, and Marmot links to the exchange or queue in the zone whose RabbitMQ pipeline reported that address. A URI without a host, such as `amqp://`, is this broker.

## Signing in

Set `username` and `password` for a RabbitMQ user. The `monitoring` tag lets the user see every virtual host. With the `management` tag, the user sees only the virtual hosts it has permissions on. For a broker that signs users in with the OAuth 2 plugin, set `token` to an access token with the matching scopes instead. RabbitMQ has no sign-in flow of its own for Marmot to start, so the plugin has no connection button.

A virtual host named in `vhosts` that the user cannot see fails the run. So does any failed read of a virtual host's exchanges, queues, bindings, policies or runtime parameters, so a denied read never empties what the catalog holds.

## Tools

| Tool | Risk | What it does |
|---|---|---|
| `get_queue_status` | Read | Returns a queue's state, message counts, consumers, memory, message rates and the policy in force on it; it never reads messages |
| `bind_queue` | Bounded, reversible | Binds a queue to an exchange with a routing key and no arguments; undone by `unbind_queue` |
| `unbind_queue` | Costly, reversible | Removes that binding; undone by `bind_queue`. Messages the exchange receives meanwhile are not routed to the queue |
| `purge_queue` | Destructive, irreversible | Deletes every ready message in a classic or quorum queue; refused for streams |

The write tools act only on the queues listed under `tools.queues`, and `purge_queue` also needs `tools.allow_purge`. With neither set, the plugin makes no changes.

```yaml
tools:
  queues:
    - vhost: "/"
      queue: "orders.created"
  allow_purge: false
```

The binding tools only touch bindings without arguments, so each is the exact undo of the other, and a binding with arguments is never removed. The plugin has no tool that changes policies: a policy applies to every object its pattern matches and replaces a queue's existing policy, so setting one cannot be cleanly taken back for one queue.

Each write is planned first, and runs only while the target still looks as it did in the plan. A purge binds the queue itself, so messages arriving after the plan are purged too. RabbitMQ has nowhere to record who made a change, so the task run and the person behind each write are written to the plugin's log.

## Triggers

`queue_unhealthy` polls the management API, every 60 seconds by default, and watches the queues of one virtual host. It fires once when a queue holds more messages than `depth_threshold`, 1000 by default, and once when a queue has no consumers. It fires again only after the queue recovers and the condition returns. A stream keeps its messages until retention removes them, so only its consumers are watched.
