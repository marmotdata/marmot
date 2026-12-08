---
kind: runbook
title: Restart Kafka
summary: How to restart the Kafka cluster safely
owners:
  - team:Platform
tags: ["#oncall", kafka]
triggers:
  - consumer lag
escalation_contact: platform@example.test
review_by: "2027-01-31"
applies_to: mrn://asset/topic/kafka/orders
---
# Restart Kafka

1. Drain the brokers one at a time.
2. Restart and wait for the ISR to recover.
