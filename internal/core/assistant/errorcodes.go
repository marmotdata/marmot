package assistant

// errorCode is why a turn went wrong, for which the panel has words. Its field keeps a plain string from passing as one, so every code is made by newErrorCode and is in allErrorCodes.
type errorCode struct{ name string }

// allErrorCodes are the codes an error message can carry, which its card's schema lists too.
var allErrorCodes []string

func newErrorCode(name string) errorCode {
	allErrorCodes = append(allErrorCodes, name)
	return errorCode{name}
}

var (
	// errStopped is kept where the person stopped an answer, or left while it was being written.
	errStopped         = newErrorCode("stopped")
	errTooLong         = newErrorCode("too_long")
	errCutOff          = newErrorCode("cut_off")
	errRefused         = newErrorCode("refused")
	errModelFailed     = newErrorCode("model_failed")
	errModelBusy       = newErrorCode("model_busy")
	errNoModel         = newErrorCode(ReasonNoModel)
	errNoDefault       = newErrorCode(ReasonNoDefault)
	errContextTooSmall = newErrorCode("context_too_small")
	errSensitiveData   = newErrorCode("sensitive_data")
)
