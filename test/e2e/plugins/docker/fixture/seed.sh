# Runs inside the fixture's own daemon container. Everything it starts is a copy of that container's busybox.
set -eu
[ "$(docker info --format '{{.Name}}')" = marmot-e2e-dind ] || { echo "not the fixture's daemon"; exit 1; }

mkdir -p /build/lib /build/bin /srv/media /srv/films /data/compose/7
cp /bin/busybox /build/bin/ && cp /lib/ld-musl-*.so.1 /build/lib/
cat > /build/Dockerfile <<'END'
FROM scratch
COPY bin /bin
COPY lib /lib
RUN ["/bin/busybox", "--install", "-s", "/bin"]
ARG SOURCE
LABEL org.opencontainers.image.source=$SOURCE
LABEL build.token=MARMOT_CANARY_e2e
ENV IMAGE_SECRET=MARMOT_CANARY_e2e
CMD ["sleep", "100000"]
END
docker build -q -t home/web:1 --build-arg SOURCE=https://ci:MARMOT_CANARY_e2e@git.example.com/home/web /build
docker build -q -t home/db:1 --build-arg SOURCE=https://git.example.com/home/db /build
docker build -q -t home/watchtower:1 --build-arg SOURCE=https://git.example.com/home/watchtower /build
docker tag home/db:1 home/unused:1
docker tag home/web:1 aaa/other-tag:1

cat > /srv/media/compose.yaml <<'END'
name: media
services:
  web:
    image: home/web:1
    stop_grace_period: 0s
    environment:
      DB_PASSWORD: MARMOT_CANARY_e2e
      TZ: Europe/London
    ports: ["8096:80"]
    volumes: ["config:/config", "/srv/films:/films:ro"]
    networks: [media]
    depends_on: [db]
    healthcheck:
      test: ["CMD-SHELL", "echo MARMOT_CANARY_e2e > /dev/null"]
      interval: 1s
    labels:
      dashboard.key: MARMOT_CANARY_e2e
  db:
    image: home/db:1
    stop_grace_period: 0s
    command: ["sh", "-c", "echo password=MARMOT_CANARY_e2e; echo ready; sleep 100000"]
    networks: [media]
    restart: unless-stopped
volumes:
  config: {}
networks:
  media:
    ipam:
      config: [{subnet: 172.30.0.0/24}]
END
cat > /data/compose/7/docker-compose.yml <<'END'
services:
  paper:
    image: home/web:1
    stop_grace_period: 0s
    network_mode: none
    labels:
      com.centurylinklabs.watchtower.enable: "false"
END
docker compose -f /srv/media/compose.yaml up -d --wait
docker compose -f /srv/media/compose.yaml run -d --no-deps db
docker compose -p paper -f /data/compose/7/docker-compose.yml up -d

# Nobody named it and nothing uses it, so it stays out of the catalog.
docker volume create
docker volume create --opt type=tmpfs --opt device=tmpfs --opt o=size=1m --label note=MARMOT_CANARY_e2e scratch
docker run -d --name Tunnel_1.home --restart on-failure:3 -p 127.0.0.1:9000:9000/udp --label com.centurylinklabs.watchtower.enable=false home/db:1
docker run -d --name torrent --network container:Tunnel_1.home -v scratch:/downloads --privileged --label com.centurylinklabs.watchtower.enable=false home/web:1
docker run --name backup --network none --label com.centurylinklabs.watchtower.enable=false home/db:1 sh -c 'exit 3' || true
docker run -d --name watchtower home/watchtower:1
