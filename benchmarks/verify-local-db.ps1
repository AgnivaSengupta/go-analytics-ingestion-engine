param(
    [string]$Sql = "SELECT COUNT(*) AS analytics_events FROM analytics_events;"
)

$user = if ($env:POSTGRES_USER) { $env:POSTGRES_USER } else { "postgres" }
$db = if ($env:POSTGRES_DB) { $env:POSTGRES_DB } else { "analytics" }

& docker compose exec -T postgres psql -U $user -d $db -c $Sql
if ($LASTEXITCODE -ne 0) {
    throw "Failed to query local postgres"
}
