The RabbitMQ plugin reads the RabbitMQ management HTTP API and catalogues each virtual host, exchange, queue and stream. Each virtual host contains its exchanges, queues and streams. An exchange feeds the queues and exchanges it is bound to and its alternate exchange, a queue links to its dead letter exchange, from its argument or else its policy, and a shovel's source or a federation upstream feeds the exchange or queue it delivers to.

Message counts and rates change all the time, so they are left out of the catalog; the `get_queue_status` tool reads them, and never reads messages. Credentials and query strings are taken out of every shovel and federation URI before it is stored. Shovels and federation upstreams appear only when the shovel and federation plugins are enabled on the broker. The default exchange and the broker's own internal queues are always left out.

A failed read of a virtual host's exchanges, queues, bindings, policies or runtime parameters fails the run, so a denied read never empties what the catalog holds.

## Before you start

Sign in as a RabbitMQ user with the `monitoring` tag to see every virtual host; with the `management` tag, the user sees only the virtual hosts it has permissions on. For a broker that signs users in with the OAuth 2 plugin, use an access token with the matching scopes instead.

The write tools act only on the queues listed in the pipeline's **Tools** settings. RabbitMQ has nowhere to record who made a change, so the task run, chat turn or MCP call and the person behind each write are written to the plugin's log. There is no tool that changes policies: a policy applies to every object its pattern matches, so setting one cannot be cleanly taken back for one queue.

## Naming

An exchange, queue or stream is named by its virtual host and name. The default virtual host `/` appears as `-`, so the queue `orders` in it is `mrn://asset/queue/rabbitmq/-.orders`, and a name holding a dot is quoted, as in `-."orders.created"`.

Each run tells Marmot that the broker's AMQP address belongs to the pipeline's zone. A shovel or federation link to another broker names it by AMQP URI, and Marmot links to the exchange or queue in the zone whose RabbitMQ pipeline reported that address. A URI without a host, such as `amqp://`, is this broker.
