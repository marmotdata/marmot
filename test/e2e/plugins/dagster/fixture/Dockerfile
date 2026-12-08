# A Dagster webserver serving the checked-in code location in defs.py. The base is pinned by digest and Dagster by version.
FROM python@sha256:5b5fe805d367f8f5a359ded6ab2652b7f9a206453ee6ee789c0045ba6ec15016
RUN pip install --no-cache-dir dagster==1.13.32 dagster-webserver==1.13.32
WORKDIR /opt/dagster/app
COPY defs.py workspace.yaml ./
ENV DAGSTER_HOME=/opt/dagster/home
RUN mkdir -p /opt/dagster/home
EXPOSE 3000
CMD ["dagster-webserver", "-h", "0.0.0.0", "-p", "3000", "-w", "workspace.yaml"]
