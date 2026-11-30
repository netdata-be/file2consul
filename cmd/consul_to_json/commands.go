package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

func firstEnv(names ...string) string {
	for _, n := range names {
		if v := os.Getenv(n); v != "" {
			return v
		}
	}
	return ""
}

// cmdVaultLogin replaces the Python get_vault_token script: it exchanges a
// GitLab JWT for a Vault token and prints the token on stdout.
func cmdVaultLogin(args []string) int {
	log := newLogger(os.Getenv("DEBUG") != "", false)
	fs := flag.NewFlagSet("vault-login", flag.ContinueOnError)
	role := firstEnv("CI_PROJECT_NAME")
	jwt := firstEnv("VAULT_ID_TOKEN", "CI_JOB_JWT_V2", "CI_JOB_JWT")
	mount := firstEnv("JWT_AUTH_PATH")
	if mount == "" {
		mount = "jwt" // hvac default
	}
	fs.StringVar(&role, "r", role, "Role to request in VAULT_TOKEN (default $CI_PROJECT_NAME)")
	fs.StringVar(&role, "role", role, "")
	fs.StringVar(&jwt, "t", jwt, "JWT, e.g. a GitLab id_token (default $VAULT_ID_TOKEN, $CI_JOB_JWT_V2, $CI_JOB_JWT)")
	fs.StringVar(&jwt, "jwt", jwt, "")
	fs.StringVar(&mount, "jwt_auth_path", mount, "JWT auth mount path (default $JWT_AUTH_PATH or jwt)")
	fs.StringVar(&mount, "jwt-auth-path", mount, "")
	if err := fs.Parse(getoptCompat(args, "h", "rt")); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if role == "" || jwt == "" {
		log.Errorf("A role (-r / $CI_PROJECT_NAME) and a JWT (-t / $VAULT_ID_TOKEN) are required")
		return 2
	}

	e, err := vaultEndpoint(defaultVault, log)
	if err != nil {
		return exitCode(log, 2, err)
	}
	vault, err := newVaultClient(e, "", log)
	if err != nil {
		return exitCode(log, 2, err)
	}
	token, err := vault.jwtLogin(mount, role, jwt)
	if err != nil {
		log.Errorf("Vault JWT login on %s (auth/%s, role %s) failed: %v", e.url(), mount, role, err)
		return 2
	}
	fmt.Println(token)
	return 0
}

// cmdConsulToken reads a dynamic Consul token from Vault. Used by the
// entrypoint when consul_to_json itself is not run.
func cmdConsulToken(args []string) int {
	log := newLogger(os.Getenv("DEBUG") != "", false)
	fs := flag.NewFlagSet("consul-token", flag.ContinueOnError)
	path := fs.String("path", "consul/creds/tfstates", "Vault path of the Consul secrets engine role")
	envFile := fs.String("env-file", "", "Write 'export CONSUL_HTTP_TOKEN=...' to this file instead of printing the token")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	token := os.Getenv("VAULT_TOKEN")
	if token == "" {
		log.Errorf("VAULT_TOKEN is not set")
		return 2
	}
	e, err := vaultEndpoint(defaultVault, log)
	if err != nil {
		return exitCode(log, 2, err)
	}
	vault, err := newVaultClient(e, token, log)
	if err != nil {
		return exitCode(log, 2, err)
	}
	consulToken, err := vault.consulCreds(*path)
	if err != nil {
		log.Warnf("Could not read a Consul token from Vault %s at %s: %v", e.url(), *path, err)
		return 1
	}
	if *envFile != "" {
		if err := writeEnvFile(*envFile, map[string]string{"CONSUL_HTTP_TOKEN": consulToken}); err != nil {
			log.Errorf("Writing env file: %v", err)
			return 2
		}
		return 0
	}
	fmt.Println(consulToken)
	return 0
}
