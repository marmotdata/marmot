# mlflow

An MLflow 3.18.0 tracking server from the pinned image, with a SQLite backend, proxied artifacts, one worker and the background job runner turned off (it starts about a dozen consumers and needs about 2 GiB).

`fixture/seed.py` seeds it through `MlflowClient`, which calls the documented REST API: experiment churn (tags, a note), a run with a param, a metric, a logged training dataset (S3 source, schema, profile, context tag) and the `mlflow.log-model.history` tag that `log_model` writes with the model signature; registered model churn-model with one version from that run, a tag and an alias; registered model fraud-model with no versions. `seed.py break` changes churn-model's description; `seed.py remove` deletes fraud-model.

Removal asserts what web/docs/docs/MRNs/index.md documents: the deleted model's asset is deleted.

Limits: no real model artifact is logged, so the MLmodel-file signature path and `models:/` sources are not covered; the dataset's S3 bucket edge is dropped because no S3 asset exists; metric statistics are not asserted.
