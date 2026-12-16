# Test-only settings: a fixed secret, no CSRF on the REST API the test seeds through, no outbound calls.
SECRET_KEY = "e2e-only-not-a-secret-0123456789abcdef"
WTF_CSRF_ENABLED = False
TALISMAN_ENABLED = False
FEATURE_FLAGS = {}
