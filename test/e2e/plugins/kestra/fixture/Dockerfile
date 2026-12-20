# Kestra 2.1.1 without bundled plugins (pinned by digest), plus the PostgreSQL JDBC plugin jar pinned by version and checksum, so the fixture flows can use its Batch and CopyOut tasks. Kestra's plugin auto-install is off in application.yml, so nothing else is fetched at run time.
FROM kestra/kestra@sha256:958a0c0f94a965bfe8881cae6ca89d69babf8a84f74d986da1832425f729ef16
ADD --chmod=644 --checksum=sha256:6e53c0765159b36cbdc60d69e41367892c04478f6fe2aeefa2e351f1dc2c44ae https://repo.maven.apache.org/maven2/io/kestra/plugin/plugin-jdbc-postgres/4.1.3/plugin-jdbc-postgres-4.1.3.jar /app/plugins/plugin-jdbc-postgres-4.1.3.jar
COPY --chmod=644 application.yml /app/confs/application.yml
# The launcher reads this file only when it is named here.
ENV MICRONAUT_CONFIG_FILES=/app/confs/application.yml
CMD ["server", "local"]
