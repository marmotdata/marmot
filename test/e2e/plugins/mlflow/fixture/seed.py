"""Seeds the MLflow tracking server through MlflowClient, which calls the documented REST API.

  python seed.py          experiment churn with a run that logs a param, a metric, a training dataset and a model signature; registered models churn-model (one version from that run, a tag and an alias) and fraud-model (no versions)
  python seed.py break    the same, but churn-model has a different description
  python seed.py remove   delete fraud-model
"""

import json
import sys

from mlflow.entities import Dataset, DatasetInput, InputTag
from mlflow.tracking import MlflowClient

mode = sys.argv[1] if len(sys.argv) > 1 else "seed"
client = MlflowClient()

if mode == "remove":
    client.delete_registered_model("fraud-model")
    sys.exit(0)

exp_id = client.create_experiment(
    "churn",
    artifact_location="mlflow-artifacts:/churn",
    tags={"team": "ml", "mlflow.note.content": "Customer churn experiments"},
)
run = client.create_run(exp_id, run_name="baseline")
run_id = run.info.run_id
client.log_param(run_id, "max_depth", "5")
client.log_metric(run_id, "auc", 0.91)
client.log_inputs(
    run_id,
    datasets=[
        DatasetInput(
            dataset=Dataset(
                name="churn_training",
                digest="abc123",
                source_type="s3",
                source=json.dumps({"uri": "s3://ml-data/churn/train.parquet"}),
                schema=json.dumps({"mlflow_colspec": [{"name": "tenure", "type": "long", "required": True}, {"name": "plan", "type": "string", "required": False}]}),
                profile=json.dumps({"num_rows": 1000}),
            ),
            tags=[InputTag(key="mlflow.data.context", value="training")],
        )
    ],
)
# What mlflow.<flavor>.log_model records on the run: the signature of the model logged at artifact path "model".
signature_inputs = json.dumps([{"name": "tenure", "type": "long", "required": True}, {"name": "plan", "type": "string", "required": False}])
client.set_tag(run_id, "mlflow.log-model.history", json.dumps([{"run_id": run_id, "artifact_path": "model", "signature": {"inputs": signature_inputs, "outputs": None}}]))
client.set_terminated(run_id)

client.create_registered_model(
    "churn-model",
    tags={"owner": "ml"},
    description="Predicts churn" if mode != "break" else "Predicts something else",
)
client.create_model_version("churn-model", source=f"runs:/{run_id}/model", run_id=run_id)
client.set_registered_model_alias("churn-model", "champion", "1")

client.create_registered_model("fraud-model", description="Flags fraudulent orders")
