package llm

import "regexp"

// unreadableCall matches the error of a server that could not read the tool call its model wrote, as Ollama's is.
var unreadableCall = regexp.MustCompile(`(?i)pars(?:e|ing) tool call`)

// UnreadableCall reports whether a call failed because the model wrote a tool call its own server could not read. Sent the same again a model writes the same, so it is sent once more with CallAgain in front.
func UnreadableCall(err error) bool { return err != nil && unreadableCall.MatchString(err.Error()) }

// CallAgain is what the model hears then, before what it was sent.
const CallAgain = "(Your last reply held a tool call that was not valid JSON, so nothing ran. Make one call, with a plain JSON object as its input.)\n\n"
