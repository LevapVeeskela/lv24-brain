# LV24 Brain 0.34.1

## Finding a project handoff

The Home page shows handoffs for the first 12 projects you can read. Expand **Other projects** to find another one. The link opens Knowledge with the project and handoff filters set. Use Back to return to Home.

Knowledge explains which records a text search includes. Review the project selector and filter summary when opening a saved link. Clearing the search restores the list filters.

## Safer local updates

The CLI checks whether two paths refer to the same executable before applying an update. This protects the rollback copy when the update path is an alias.

On Windows a reader that allows deletion can keep its snapshot while Brain replaces a record in the same directory. If Windows blocks the replacement, Brain retries transient errors for up to 3.195 seconds of backoff. If the file stays locked, Brain reports the failure and leaves the original in place. Close the program holding the file and retry the write.

## Compatibility and rollback

This patch updates the embedded console. Existing access rules and the API are unchanged. PostgreSQL stays on schema 23 and the local index stays on schema 14. The Python launcher defaults to the matching npm version. Desktop has its own release cycle.

Follow the [deployment guide](deploy.md) and keep the previous image digest, configuration and a verified database backup. Verify both the health endpoint and a signed-in Home → Knowledge → Back navigation after deployment. To roll back this patch, restore the previous 0.34.0 image and configuration. No schema reversal is required.
