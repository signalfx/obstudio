// Package agenttest contains subprocess fixtures for agent integration tests.
package agenttest

// CodexPreflight answers Studio's App Server checks before a test stub handles
// the separate inference invocation.
const CodexPreflight = `if [ "$1" = "app-server" ]; then
	read -r initialize
	printf '%s\n' '{"id":1,"result":{}}'
	read -r initialized
	read -r config
	printf '%s\n' '{"id":2,"result":{"config":{}}}'
	read -r requirements
	printf '%s\n' '{"id":3,"result":{"requirements":null}}'
	exit
fi
`

// BlockingCodex writes the inference PID after it reads the prompt, then waits
// for the caller to cancel it.
const BlockingCodex = "#!/bin/sh\n" + CodexPreflight + `/bin/cat >/dev/null
echo $$ > "$CONVERSION_TEST_MARKER"
/bin/sleep 30 & wait
`
