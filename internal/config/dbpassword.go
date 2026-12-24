package config

import (
	"encoding/json"
	"fmt"
)

// EnvDatabasePasswordCommand is this server's own setting, in place of HINDSIGHT_API_DATABASE_CONNECT_HOOK.
const EnvDatabasePasswordCommand = "HINDSIGHT_GO_DATABASE_PASSWORD_COMMAND"

func (p *parser) databasePasswordCommand() ([]string, error) {
	raw := pyStrip(p.vars[EnvDatabasePasswordCommand])
	if raw == "" {
		return nil, nil
	}
	var argv []string
	if err := json.Unmarshal([]byte(raw), &argv); err != nil || len(argv) == 0 || argv[0] == "" {
		return nil, &Error{Msg: fmt.Sprintf(`%s must be a JSON list with the program and its arguments, such as ["/usr/local/bin/db-password", "--host", "{host}"]; no shell reads it`,
			EnvDatabasePasswordCommand)}
	}
	return argv, nil
}
