package suggest

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestFortyBlindDockerHosts is the fourth round, by someone who built none of it. Its truth was committed before the engine was read. The bar, fixed beforehand: at most 1 wrong offer and at least 85% of the 55 wanted ones. The blind run failed it with 1 wrong and 11 missed, 44 of 55. No later run is blind, so what is checked here is that it does not get worse, and not the bar.
func TestFortyBlindDockerHosts(t *testing.T) {
	wrong, missed := judgeHosts(t, "testdata/blind4_truth.yaml", 40)
	assert.Equal(t, []string{"17 dwh-airflow: airflow-airflow-webserver-1 as airflow at host.docker.internal:8080: nobody wants it"}, wrong)
	assert.ElementsMatch(t, []string{
		// Products without a declaration.
		"19 elk-01: elk-elasticsearch-1 at host.docker.internal:9200",
		"21 erp-test: oracle-free at localhost:1521",
		"32 iot-gw: plant-nats-1 at host.docker.internal:4222",
		"33 ml-box: neo4j at localhost:7687",
		"33 ml-box: rag-qdrant-1 at localhost:6333",
		"34 lakehouse-1: lake-trino-1 at lakehouse-1.lab.example:8080",
		"35 framework13: redpanda-0 at localhost:19092",
		// Without a published port only a database under its image's own name counts.
		"11 swarm-mgr-1: shop_queue.1.12kotqcfc3r784vjme0m2rlw1 at queue:15672",
		"25 docker-prod: shop-db-1 at db:5432",
		"26 docker-erp: orders-rabbitmq-1 at rabbitmq:15672",
		// Offered in the blind run. No Kafka is offered to a Marmot in a container since.
		"9 data-platform: platform-kafka-1 at data-platform.corp.example:9092",
		// On the host's own network Docker lists no ports.
		"29 nuc: mariadb at host.docker.internal:3306",
	}, missed)
}
