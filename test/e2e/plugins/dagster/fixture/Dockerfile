# A Dagster webserver serving the checked-in code location in defs.py. The base is pinned by digest and Dagster by version.
FROM python@sha256:f184ac0582d6fbb935f7398493e0e2dc0a378afb0ee0ce9fe9cf42529e419f76
RUN pip install --no-cache-dir dagster==1.13.35 dagster-webserver==1.13.35
WORKDIR /opt/dagster/app
COPY defs.py workspace.yaml ./
ENV DAGSTER_HOME=/opt/dagster/home
RUN mkdir -p /opt/dagster/home
COPY dagster.yaml /opt/dagster/home/
EXPOSE 3000
CMD ["dagster-webserver", "-h", "0.0.0.0", "-p", "3000", "-w", "workspace.yaml"]
