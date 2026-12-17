---
sidebar_position: 6
title: Start tasks from your alerts
description: Connect Alertmanager, Grafana or Datadog so an alert can start a task.
---

# Start tasks from your alerts

Connect your alerting system so an alert can start a [task](index.md). Alertmanager, Grafana and Datadog are supported. Your alerting system sends alerts to an address Marmot gives you, with a secret that proves they came from it.

## Before you start

- Your role holds `task:manage` and `iam:manage`, because an alert source can start any task.
- You can add a webhook in your alerting system.

## Add an alert source

1. Open **Settings → Tasks** and select **Add alert source**.
2. Give it a **Name**, such as `Production Alertmanager`, and choose the **Alerting system**.
3. Select **Create alert source**.
4. Copy the **Address** and the **Secret**. Marmot shows the secret only once.

## Send alerts to it

In your alerting system, add a webhook pointing at the address.

For Alertmanager, put the secret in the receiver's `authorization` credentials:

```yaml
receivers:
  - name: marmot
    webhook_configs:
      - url: <address>
        http_config:
          authorization:
            credentials_file: /etc/alertmanager/marmot-secret
```

For Grafana, add a webhook contact point and set the secret as its HMAC secret.

For Datadog, add a webhook with a custom header `X-Marmot-Webhook-Secret` set to the secret.

You can also set up an alert source from a task. In its **Starts** step, choose **When something happens** and an alerting system under **Alerts**, then select **Set up Alertmanager** or the button for your system. For Grafana, **Connect Grafana** lets tasks hear its alerts through a Grafana pipeline with no alert source. **Use a webhook instead** sets up an alert source, which delivers alerts sooner.

## Start a task from it

1. In the task's **Starts** step, choose **When something happens**.
2. Under **Where from**, choose your alerting system under **Alerts**.
3. Under **What happens**, choose **An alert starts firing**, **An alert resolves** or both.
4. Optional: under **Only when**, narrow it to some **Severities**, **Alert sources** or labels with **Add label matcher**.

To check it works, fire a test alert. A run appears on the Tasks page straight away.

## Replace the secret

If the secret may have leaked, select **Replace secret** in the alert source's menu under **Settings → Tasks**. The old address and secret stop working at once, so update your alerting system straight away.
