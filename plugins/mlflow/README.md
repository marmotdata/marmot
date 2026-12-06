The MLflow plugin catalogues a tracking server's registered models, experiments and the datasets logged to model runs. Each Model asset carries the run behind its newest version: hyperparameters, latest metric values, the experiment it came from and the input features of its signature. An experiment PRODUCES its models, each dataset FEEDS the model trained on it, and a dataset read from `s3://` or `gs://` is fed by the bucket asset the S3 or GCS plugin creates.

The tracking server is contacted anonymously unless you set `username` and `password` (MLflow's basic auth) or `token` (a bearer token, for a server behind a proxy).

## Model signatures

Features come from the run's `mlflow.log-model.history` tag. When the run has none, the plugin reads the logged model's MLmodel file, which needs a tracking server that serves its own artifacts (`--serve-artifacts`). A model whose signature cannot be found is still catalogued, without features.

Set `zone` when you catalogue more than one tracking server, for example `mrn://asset/model/mlflow@prod/churn-predictor`.
