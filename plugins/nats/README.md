The NATS plugin catalogues the JetStream streams on a NATS server through the JetStream API, with each stream's configuration and current state: subjects, retention, limits, message counts and consumers. Core NATS subjects are not persistent, so they are not catalogued.

## Required permissions

JetStream must be enabled on the server (start it with `-js`, or enable it in `nats-server.conf`). The connecting user needs access to the JetStream API, `$JS.API.>`.

TLS is on by default. Turn it off for a server that does not offer TLS.
