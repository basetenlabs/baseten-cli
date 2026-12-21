package e2etests

import (
	"encoding/json"
	"fmt"
	"time"
)

// Values written by the settings phases. The deployment and environment phases
// write different values for the same fields so a later write cannot be
// mistaken for an earlier one, and every value is far enough from the API
// defaults that an unapplied write shows up as a mismatch rather than a pass.
// Replica counts are never touched: raising them would actually scale the
// deployment.
const (
	deploymentAutoscalingWindow  = 630
	deploymentScaleDownDelay     = 930
	deploymentConcurrencyTarget  = 2
	environmentAutoscalingWindow = 660
	environmentScaleDownDelay    = 960
	environmentConcurrencyTarget = 3

	// The API floor is 60 seconds.
	environmentRampUpDurationSeconds = 90
	environmentCleanupStrategy       = "SCALE_TO_ZERO"
)

// deploymentAutoscalingResponseJSON is everything the deployment autoscaling
// endpoint returns: it does not echo the deployment back. UNCHANGED means the
// values already matched and nothing was written, and QUEUED means the write
// landed but has not reached the running deployment yet, so the status is worth
// logging when an assertion below fails.
type deploymentAutoscalingResponseJSON struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

// environmentUpdateResponseJSON is the environment PATCH response. Only the
// environment is read: the status and message beside it are deprecated, kept
// from when this endpoint updated autoscaling alone.
type environmentUpdateResponseJSON struct {
	Environment environmentSettingsJSON `json:"environment"`
}

// autoscalingSettingsJSON is the subset of the autoscaling settings carried by
// both the deployment and the environment describe payloads.
type autoscalingSettingsJSON struct {
	MinReplica        int  `json:"min_replica"`
	MaxReplica        int  `json:"max_replica"`
	AutoscalingWindow *int `json:"autoscaling_window"`
	ScaleDownDelay    *int `json:"scale_down_delay"`
	ConcurrencyTarget int  `json:"concurrency_target"`
}

type deploymentSettingsJSON struct {
	Name string `json:"name"`
	// Status is asserted nowhere, but a transient status is why an update can be
	// queued rather than applied, so it is worth logging.
	Status              string                   `json:"status"`
	AutoscalingSettings *autoscalingSettingsJSON `json:"autoscaling_settings"`
}

type environmentSettingsJSON struct {
	Name                string                  `json:"name"`
	AutoscalingSettings autoscalingSettingsJSON `json:"autoscaling_settings"`
	PromotionSettings   struct {
		PromotionCleanupStrategy *string `json:"promotion_cleanup_strategy,omitempty"`
		RampUpDurationSeconds    *int    `json:"ramp_up_duration_seconds,omitempty"`
		RollingDeploy            *bool   `json:"rolling_deploy,omitempty"`
	} `json:"promotion_settings"`
	AutoscalingSchedules *schedulesJSON `json:"autoscaling_schedules,omitempty"`
}

// schedulesJSON is the environment's schedule collection, which is the shape
// `autoscaling-schedule list` prints on its own.
type schedulesJSON struct {
	Timezone  *string        `json:"timezone,omitempty"`
	Schedules []scheduleJSON `json:"schedules"`
}

// scheduleJSON reads either shape of schedule: the recurring fields and the
// one-time fields are both optional here, so a reshape can be asserted by
// which set is populated.
type scheduleJSON struct {
	ID                  string `json:"id"`
	Name                string `json:"name"`
	Cadence             string `json:"cadence"`
	Enabled             bool   `json:"enabled"`
	AutoscalingSettings struct {
		MinReplica        int  `json:"min_replica"`
		MaxReplica        int  `json:"max_replica"`
		ConcurrencyTarget *int `json:"concurrency_target"`
	} `json:"autoscaling_settings"`

	Weekdays    []string `json:"weekdays,omitempty"`
	StartHour   *int     `json:"start_hour,omitempty"`
	StartMinute *int     `json:"start_minute,omitempty"`
	EndHour     *int     `json:"end_hour,omitempty"`
	EndMinute   *int     `json:"end_minute,omitempty"`

	StartAt *time.Time `json:"start_at,omitempty"`
	EndAt   *time.Time `json:"end_at,omitempty"`
}

// describeDeployment reads the initial deployment's current settings.
func (l *lifecycle) describeDeployment(e *e2eEnv) deploymentSettingsJSON {
	e.T.Helper()
	out := e.mustCLI("model", "deployment", "describe",
		"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--output", "json")
	var deployment deploymentSettingsJSON
	e.NoError(json.Unmarshal([]byte(out), &deployment))
	e.NotNil(deployment.AutoscalingSettings, "deployment has no autoscaling settings")
	return deployment
}

// describeEnvironment reads the production environment's current settings.
func (l *lifecycle) describeEnvironment(e *e2eEnv) environmentSettingsJSON {
	e.T.Helper()
	out := e.mustCLI("model", "environment", "describe",
		"--model-id", l.modelID, "--environment", "production", "--output", "json")
	var environment environmentSettingsJSON
	e.NoError(json.Unmarshal([]byte(out), &environment))
	return environment
}

// listSchedules reads the production environment's schedule collection through
// the list command, which prints the collection rather than the environment.
func (l *lifecycle) listSchedules(e *e2eEnv) schedulesJSON {
	e.T.Helper()
	out := e.mustCLI("model", "environment", "autoscaling-schedule", "list",
		"--model-id", l.modelID, "--environment", "production", "--output", "json")
	var schedules schedulesJSON
	e.NoError(json.Unmarshal([]byte(out), &schedules))
	return schedules
}

// findSchedule returns the schedule with the given name, failing when absent.
func findSchedule(e *e2eEnv, schedules schedulesJSON, name string) scheduleJSON {
	e.T.Helper()
	for _, schedule := range schedules.Schedules {
		if schedule.Name == name {
			return schedule
		}
	}
	e.T.Fatalf("no autoscaling schedule named %q in %d schedules", name, len(schedules.Schedules))
	return scheduleJSON{}
}

// DeploymentSettings renames the deployment and updates its autoscaling
// settings. A deployment serving an environment is updated through that
// environment server-side, so each write is also asserted on the environment.
func (l *lifecycle) DeploymentSettings(e *e2eEnv) {
	e.run("Rename", func(e *e2eEnv) {
		renamed := fmt.Sprintf("cli-e2e-renamed-%s", randomSuffix(e.T))
		e.mustCLI("model", "deployment", "rename",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID, "--new-name", renamed)
		e.Equal(renamed, l.describeDeployment(e).Name)

		// Renamed back so the later name-based lookups still resolve.
		e.mustCLI("model", "deployment", "rename",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID,
			"--new-name", l.deploymentName)
		e.Equal(l.deploymentName, l.describeDeployment(e).Name)
	})

	e.run("UpdateAutoscaling", func(e *e2eEnv) {
		before := l.describeDeployment(e)
		out := e.mustCLI("model", "deployment", "update-autoscaling",
			"--model-id", l.modelID, "--deployment-id", l.initialDeploymentID,
			"--autoscaling-window", fmt.Sprint(deploymentAutoscalingWindow),
			"--scale-down-delay", fmt.Sprint(deploymentScaleDownDelay),
			"--concurrency-target", fmt.Sprint(deploymentConcurrencyTarget),
			"--output", "json")
		var resp deploymentAutoscalingResponseJSON
		e.NoError(json.Unmarshal([]byte(out), &resp))
		e.T.Logf("update-autoscaling returned %s (%s); deployment status was %s",
			resp.Status, resp.Message, before.Status)

		// The omitted replica counts are left alone.
		deployment := l.describeDeployment(e)
		e.Equal(before.AutoscalingSettings.MinReplica, deployment.AutoscalingSettings.MinReplica)
		e.Equal(before.AutoscalingSettings.MaxReplica, deployment.AutoscalingSettings.MaxReplica)

		// The changed values are asserted on the environment, not on the
		// deployment. A deployment serving a stable environment is written
		// through that environment, and only the environment baseline is written
		// synchronously: an ACCEPTED response means the deployment's own copy is
		// queued, so reading it back here races the queue.
		environment := l.describeEnvironment(e)
		e.Equal(deploymentAutoscalingWindow, *environment.AutoscalingSettings.AutoscalingWindow)
		e.Equal(deploymentScaleDownDelay, *environment.AutoscalingSettings.ScaleDownDelay)
		e.Equal(deploymentConcurrencyTarget, environment.AutoscalingSettings.ConcurrencyTarget)
	})
}

// EnvironmentSettings updates the production environment's autoscaling and
// promotion settings. Rolling deploy is deliberately left alone: turning it on
// would change how the later Redeploy phase behaves, and an in-progress rolling
// promotion makes the backend reject further settings updates.
func (l *lifecycle) EnvironmentSettings(e *e2eEnv) {
	e.run("UpdateAutoscaling", func(e *e2eEnv) {
		out := e.mustCLI("model", "environment", "update-autoscaling",
			"--model-id", l.modelID, "--environment", "production",
			"--autoscaling-window", fmt.Sprint(environmentAutoscalingWindow),
			"--scale-down-delay", fmt.Sprint(environmentScaleDownDelay),
			"--concurrency-target", fmt.Sprint(environmentConcurrencyTarget),
			"--output", "json")
		var resp environmentUpdateResponseJSON
		e.NoError(json.Unmarshal([]byte(out), &resp))

		// The PATCH echoes the updated environment, which must agree with a
		// subsequent read.
		e.Equal(environmentAutoscalingWindow, *resp.Environment.AutoscalingSettings.AutoscalingWindow)

		environment := l.describeEnvironment(e)
		e.Equal(environmentAutoscalingWindow, *environment.AutoscalingSettings.AutoscalingWindow)
		e.Equal(environmentScaleDownDelay, *environment.AutoscalingSettings.ScaleDownDelay)
		e.Equal(environmentConcurrencyTarget, environment.AutoscalingSettings.ConcurrencyTarget)

		// The deployment's own copy is deliberately not read here, for the same
		// reason as the deployment phase: it is written through the queue.
	})

	e.run("UpdatePromotion", func(e *e2eEnv) {
		before := l.describeEnvironment(e)
		e.mustCLI("model", "environment", "update-promotion",
			"--model-id", l.modelID, "--environment", "production",
			"--ramp-up-duration-seconds", fmt.Sprint(environmentRampUpDurationSeconds),
			"--promotion-cleanup-strategy", "scale-to-zero")

		environment := l.describeEnvironment(e)
		e.Equal(environmentRampUpDurationSeconds, *environment.PromotionSettings.RampUpDurationSeconds)
		e.Equal(environmentCleanupStrategy, *environment.PromotionSettings.PromotionCleanupStrategy)

		// Rolling deploy was omitted, so it is unchanged.
		e.Equal(before.PromotionSettings.RollingDeploy, environment.PromotionSettings.RollingDeploy)
	})
}

// AutoscalingSchedule drives the schedule collection through its full lifecycle.
// Every schedule is created disabled: an enabled schedule whose window happens
// to be open when CI runs would scale the deployment, and an enabled schedule
// also makes the backend defer environment autoscaling edits to the reconciler
// rather than writing the deployment, which would invalidate the assertions in
// the phases above. That is also why this phase runs last.
func (l *lifecycle) AutoscalingSchedule(e *e2eEnv) {
	dailyName := fmt.Sprintf("cli-e2e-daily-%s", randomSuffix(e.T))
	hourlyName := fmt.Sprintf("cli-e2e-hourly-%s", randomSuffix(e.T))
	// Renamed by the Rename sub-test, and the target of everything after it.
	renamedName := dailyName + "-renamed"

	e.run("Create", func(e *e2eEnv) {
		e.mustCLI("model", "environment", "autoscaling-schedule", "create",
			"--model-id", l.modelID, "--environment", "production",
			"--name", dailyName, "--cadence", "daily",
			"--weekdays", "monday,wednesday",
			"--start-hour", "3", "--start-minute", "15",
			"--end-hour", "4", "--end-minute", "45",
			"--timezone", "America/New_York",
			"--min-replica", "1", "--max-replica", "1",
			"--enabled", "false")

		schedules := l.listSchedules(e)
		e.Equal("America/New_York", *schedules.Timezone)
		schedule := findSchedule(e, schedules, dailyName)
		e.NotEmpty(schedule.ID)
		e.Equal("DAILY", schedule.Cadence)
		e.False(schedule.Enabled)
		e.Equal([]string{"MONDAY", "WEDNESDAY"}, schedule.Weekdays)
		e.Equal(3, *schedule.StartHour)
		e.Equal(15, *schedule.StartMinute)
		e.Equal(4, *schedule.EndHour)
		e.Equal(45, *schedule.EndMinute)
		e.Equal(1, schedule.AutoscalingSettings.MinReplica)
		e.Equal(1, schedule.AutoscalingSettings.MaxReplica)

		// An override the create omitted is null, meaning inherit.
		e.Nil(schedule.AutoscalingSettings.ConcurrencyTarget)

		// The environment describe carries the same collection, which is what
		// makes the collection visible without the dedicated list command.
		environment := l.describeEnvironment(e)
		e.NotNil(environment.AutoscalingSchedules, "environment describe omitted the schedules")
		findSchedule(e, *environment.AutoscalingSchedules, dailyName)
	})

	e.run("UpdateMerges", func(e *e2eEnv) {
		before := findSchedule(e, l.listSchedules(e), dailyName)
		e.mustCLI("model", "environment", "autoscaling-schedule", "update",
			"--model-id", l.modelID, "--environment", "production",
			"--schedule-name", dailyName, "--concurrency-target", "5")

		after := findSchedule(e, l.listSchedules(e), dailyName)
		e.Equal(5, *after.AutoscalingSettings.ConcurrencyTarget)

		// Everything the update did not mention survived the wholesale replace
		// the API performs, which is the point of the read-and-merge.
		e.Equal(before.ID, after.ID)
		e.Equal(before.Cadence, after.Cadence)
		e.Equal(before.Enabled, after.Enabled)
		e.Equal(before.Weekdays, after.Weekdays)
		e.Equal(before.StartHour, after.StartHour)
		e.Equal(before.StartMinute, after.StartMinute)
		e.Equal(before.EndHour, after.EndHour)
		e.Equal(before.EndMinute, after.EndMinute)
		e.Equal(before.AutoscalingSettings.MinReplica, after.AutoscalingSettings.MinReplica)
		e.Equal(before.AutoscalingSettings.MaxReplica, after.AutoscalingSettings.MaxReplica)
	})

	e.run("Rename", func(e *e2eEnv) {
		before := findSchedule(e, l.listSchedules(e), dailyName)
		e.mustCLI("model", "environment", "autoscaling-schedule", "update",
			"--model-id", l.modelID, "--environment", "production",
			"--schedule-name", dailyName, "--name", renamedName)

		after := findSchedule(e, l.listSchedules(e), renamedName)
		e.Equal(before.ID, after.ID, "rename should keep the schedule id")
	})

	e.run("Reshape", func(e *e2eEnv) {
		before := findSchedule(e, l.listSchedules(e), renamedName)
		// Well past now, since the API rejects a one-time window in the past, and
		// on a Monday, since the API also rejects a one-time window that
		// intersects a recurring one and CreateSecond adds a Saturday schedule.
		startAt := time.Now().Add(30 * 24 * time.Hour).Truncate(time.Minute)
		for startAt.Weekday() != time.Monday {
			startAt = startAt.AddDate(0, 0, 1)
		}
		endAt := startAt.Add(2 * time.Hour)
		layout := "2006-01-02T15:04"

		e.mustCLI("model", "environment", "autoscaling-schedule", "update",
			"--model-id", l.modelID, "--environment", "production",
			"--schedule-name", renamedName, "--cadence", "one-time",
			"--start-at", startAt.Format(layout), "--end-at", endAt.Format(layout))

		after := findSchedule(e, l.listSchedules(e), renamedName)
		e.Equal("ONE_TIME", after.Cadence)
		e.Equal(before.ID, after.ID)
		e.False(after.Enabled, "reshape should carry the enabled state over")
		e.Equal(before.AutoscalingSettings.MinReplica, after.AutoscalingSettings.MinReplica)
		e.Equal(before.AutoscalingSettings.ConcurrencyTarget, after.AutoscalingSettings.ConcurrencyTarget)

		e.NotNil(after.StartAt, "one-time schedule has no start_at")
		e.NotNil(after.EndAt, "one-time schedule has no end_at")
		e.True(after.StartAt.Equal(startAt), "start_at %s != %s", after.StartAt, startAt)
		e.True(after.EndAt.Equal(endAt), "end_at %s != %s", after.EndAt, endAt)

		// The recurring fields the old shape used are gone.
		e.Empty(after.Weekdays)
	})

	e.run("UpdateSettings", func(e *e2eEnv) {
		e.mustCLI("model", "environment", "autoscaling-schedule", "update-settings",
			"--model-id", l.modelID, "--environment", "production", "--timezone", "UTC")

		e.Equal("UTC", *l.listSchedules(e).Timezone)
	})

	e.run("CreateSecond", func(e *e2eEnv) {
		// The timezone is omitted here: it belongs to the collection, which
		// already has one.
		e.mustCLI("model", "environment", "autoscaling-schedule", "create",
			"--model-id", l.modelID, "--environment", "production",
			"--name", hourlyName, "--cadence", "hourly",
			"--weekdays", "saturday", "--start-minute", "0", "--end-minute", "30",
			"--min-replica", "1", "--max-replica", "1",
			"--enabled", "false")

		schedules := l.listSchedules(e)
		e.Len(schedules.Schedules, 2)
		e.Equal("HOURLY", findSchedule(e, schedules, hourlyName).Cadence)
		// Creating a second schedule leaves the first one alone.
		findSchedule(e, schedules, renamedName)
	})

	e.run("DeleteByID", func(e *e2eEnv) {
		hourly := findSchedule(e, l.listSchedules(e), hourlyName)
		e.mustCLI("model", "environment", "autoscaling-schedule", "delete",
			"--model-id", l.modelID, "--environment", "production", "--schedule-id", hourly.ID)

		schedules := l.listSchedules(e)
		e.Len(schedules.Schedules, 1)
		findSchedule(e, schedules, renamedName)
	})

	e.run("DeleteByName", func(e *e2eEnv) {
		e.mustCLI("model", "environment", "autoscaling-schedule", "delete",
			"--model-id", l.modelID, "--environment", "production", "--schedule-name", renamedName)

		e.Empty(l.listSchedules(e).Schedules)
	})
}
