# Publishes the media project's port somewhere else, so the assets no longer match expected.json.
sed -i 's/8096:80/8097:80/' /srv/media/compose.yaml
docker compose -f /srv/media/compose.yaml up -d --wait
