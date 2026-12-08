# Superset 6.1.0 (pinned by digest) plus the PostgreSQL driver, which the image leaves out; adding drivers by building on the image is what Superset's docs describe.
FROM apache/superset@sha256:16b50bbef6648912a79e3293d418fefa743ce555d36c5af6b85d859119ed7f88
USER root
RUN uv pip install --no-cache --python /app/.venv/bin/python psycopg2-binary==2.9.10
COPY superset_config.py /app/superset_config.py
USER superset
