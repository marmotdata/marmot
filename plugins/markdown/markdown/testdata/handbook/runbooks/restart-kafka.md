---
owners:
  - team:Data Platform
  - alice@example.com
tags: [kafka, "#on-call"]
applies_to:
  - mrn://asset/topic/kafka/orders
  - orders-consumer
review_by: 2027-01-15
triggers:
  - KafkaConsumerLagHigh
escalation_contact: "#data-platform on-call"
---
# Restart the Kafka consumers

Use this when the orders consumers stop making progress and lag keeps
growing.

## Steps

1. Scale the consumer down.
2. Scale it back up.
