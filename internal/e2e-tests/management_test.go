package e2etests

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

// TestE2EManagement exercises the management-API commands (api-key, secret,
// user, team, whoami) against a real backend.
func TestE2EManagement(t *testing.T) {
	e := newE2E(t)
	e.run("APIKey", managementAPIKey)
	e.run("Secret", managementSecret)
	e.run("User", managementUser)
	e.run("Team", managementTeam)
	e.run("Whoami", managementWhoami)
	e.run("Describe", managementDescribe)
}

// managementAPIKey creates, lists, and deletes a personal API key.
func managementAPIKey(e *e2eEnv) {
	keyName := fmt.Sprintf("cli-e2e-apikey-%s", randomSuffix(e.T))
	// Cleanup runs only if the test failed before its own delete step.
	e.T.Cleanup(func() {
		if !e.T.Failed() {
			return
		}
		ctx, cancel := e.cleanupTimeout(30 * time.Second)
		defer cancel()
		if _, errOut, err := e.cliRetryOn500(ctx, "org", "api-key", "delete", "--name", keyName); err != nil {
			e.T.Logf("cleanup delete failed (may already be gone): %v\nstderr: %s", err, errOut)
		}
	})

	expiresAt := time.Now().Add(1 * time.Hour).UTC().Format(time.RFC3339)
	createOut := e.mustCLI("org", "api-key", "create",
		"--type", "personal", "--name", keyName, "--expires-at", expiresAt, "--output", "json")
	var created struct {
		ApiKey string `json:"api_key"`
	}
	e.NoError(json.Unmarshal([]byte(createOut), &created))
	e.NotEmpty(created.ApiKey, "create response missing api_key")

	listOut := e.mustCLI("org", "api-key", "list", "--output", "json")
	var listed struct {
		Keys []struct {
			Name   *string `json:"name,omitempty"`
			Prefix string  `json:"prefix"`
		} `json:"keys"`
	}
	e.NoError(json.Unmarshal([]byte(listOut), &listed))
	found := false
	for _, k := range listed.Keys {
		if k.Name != nil && *k.Name == keyName {
			found = true
			e.NotEmpty(k.Prefix)
			break
		}
	}
	e.True(found, "api key %q missing from list", keyName)

	ctx, cancel := e.timeout(defaultCLITimeout)
	defer cancel()
	_, errOut, err := e.cliRetryOn500(ctx, "org", "api-key", "delete", "--name", keyName)
	e.NoError(err, "stderr: %s", errOut)
	afterOut := e.mustCLI("org", "api-key", "list", "--output", "json")
	var after struct {
		Keys []struct {
			Name *string `json:"name,omitempty"`
		} `json:"keys"`
	}
	e.NoError(json.Unmarshal([]byte(afterOut), &after))
	for _, k := range after.Keys {
		if k.Name != nil {
			e.NotEqual(keyName, *k.Name, "api key still present after delete")
		}
	}
}

// managementSecret sets, lists, and deletes a secret.
func managementSecret(e *e2eEnv) {
	secretName := fmt.Sprintf("cli-e2e-secret-%s", randomSuffix(e.T))
	// Cleanup runs only if the test failed before its own delete step.
	e.T.Cleanup(func() {
		if !e.T.Failed() {
			return
		}
		ctx, cancel := e.cleanupTimeout(30 * time.Second)
		defer cancel()
		if _, errOut, err := e.cliCtx(ctx, "org", "secret", "delete", "--name", secretName); err != nil {
			e.T.Logf("cleanup delete failed (may already be gone): %v\nstderr: %s", err, errOut)
		}
	})

	setOut := e.mustCLIStdin("secret-value-1\n",
		"org", "secret", "set", "--name", secretName, "--output", "json")
	var set struct {
		Name string `json:"name"`
	}
	e.NoError(json.Unmarshal([]byte(setOut), &set))
	e.Equal(secretName, set.Name)

	listOut := e.mustCLI("org", "secret", "list", "--output", "json")
	var listed struct {
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	e.NoError(json.Unmarshal([]byte(listOut), &listed))
	found := false
	for _, s := range listed.Secrets {
		if s.Name == secretName {
			found = true
			break
		}
	}
	e.True(found, "secret %s missing from list", secretName)

	e.mustCLI("org", "secret", "delete", "--name", secretName)
	afterOut := e.mustCLI("org", "secret", "list", "--output", "json")
	var after struct {
		Secrets []struct {
			Name string `json:"name"`
		} `json:"secrets"`
	}
	e.NoError(json.Unmarshal([]byte(afterOut), &after))
	for _, s := range after.Secrets {
		e.NotEqual(secretName, s.Name, "secret still present after delete")
	}
}

// managementUser lists workspace users and describes the caller by "me" and by
// ID.
func managementUser(e *e2eEnv) {
	meOut := e.mustCLI("org", "user", "describe", "--user-id", "me", "--output", "json")
	var me struct {
		UserID string `json:"user_id"`
		Email  string `json:"email"`
	}
	e.NoError(json.Unmarshal([]byte(meOut), &me))
	e.NotEmpty(me.UserID, "describe me missing user_id")

	listOut := e.mustCLI("org", "user", "list", "--output", "json")
	var list struct {
		Items []struct {
			UserID string `json:"user_id"`
		} `json:"items"`
	}
	e.NoError(json.Unmarshal([]byte(listOut), &list))
	found := false
	for _, u := range list.Items {
		if u.UserID == me.UserID {
			found = true
			break
		}
	}
	e.True(found, "caller %s missing from user list", me.UserID)

	// Describing by explicit ID returns the same user.
	byIDOut := e.mustCLI("org", "user", "describe", "--user-id", me.UserID, "--output", "json")
	var byID struct {
		UserID string `json:"user_id"`
	}
	e.NoError(json.Unmarshal([]byte(byIDOut), &byID))
	e.Equal(me.UserID, byID.UserID)

	// Describing by email (server-side ?email= filter) resolves the same user.
	e.NotEmpty(me.Email, "describe me missing email")
	byEmailOut := e.mustCLI("org", "user", "describe", "--user-email", me.Email, "--output", "json")
	var byEmail struct {
		UserID string `json:"user_id"`
	}
	e.NoError(json.Unmarshal([]byte(byEmailOut), &byEmail))
	e.Equal(me.UserID, byEmail.UserID)
}

// managementTeam lists teams and describes the default team by ID.
func managementTeam(e *e2eEnv) {
	listOut := e.mustCLI("org", "team", "list", "--output", "json")
	var list struct {
		Teams []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Default bool   `json:"default"`
		} `json:"teams"`
	}
	e.NoError(json.Unmarshal([]byte(listOut), &list))
	e.NotEmpty(list.Teams, "team list is empty")

	// Every org has a default team; describe it by ID.
	team := list.Teams[0]
	for _, tm := range list.Teams {
		if tm.Default {
			team = tm
			break
		}
	}
	descOut := e.mustCLI("org", "team", "describe", "--team", team.ID, "--output", "json")
	var desc struct {
		ID string `json:"id"`
	}
	e.NoError(json.Unmarshal([]byte(descOut), &desc))
	e.Equal(team.ID, desc.ID)

	// Describing by name resolves the same team.
	e.NotEmpty(team.Name, "team missing name")
	byNameOut := e.mustCLI("org", "team", "describe", "--team", team.Name, "--output", "json")
	var byName struct {
		ID string `json:"id"`
	}
	e.NoError(json.Unmarshal([]byte(byNameOut), &byName))
	e.Equal(team.ID, byName.ID)
}

// managementWhoami resolves the authenticated user.
func managementWhoami(e *e2eEnv) {
	out := e.mustCLI("whoami", "--output", "json")
	var resp struct {
		UserID string `json:"user_id"`
	}
	e.NoError(json.Unmarshal([]byte(out), &resp))
	e.NotEmpty(resp.UserID, "whoami missing user_id")
}

func managementDescribe(e *e2eEnv) {
	out := e.mustCLI("org", "describe", "--output", "json")
	var resp struct {
		OrgID string `json:"org_id"`
	}
	e.NoError(json.Unmarshal([]byte(out), &resp))
	e.NotEmpty(resp.OrgID, "org describe missing org_id")
}
