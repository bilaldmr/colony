using MySqlConnector;
using Npgsql;

namespace Colony.Tests;

/// <summary>
/// The registry's queries against the real engines, with the schema from the
/// Go migrations. Needs COLONY_TEST_DB_HOST and the ports of make testdb-up;
/// skipped otherwise.
/// </summary>
public sealed class RegistryTests : IDisposable
{
    private readonly Secrets secrets = new();

    public void Dispose() => secrets.Dispose();

    private static string Migrations(string engine) =>
        Path.Join(AppContext.BaseDirectory, "../../../../../../../internal/adapters/sqldb/migrations", engine);

    private static (string Host, int Port) Server(string portVar)
    {
        var host = Environment.GetEnvironmentVariable("COLONY_TEST_DB_HOST");
        var port = Environment.GetEnvironmentVariable(portVar);
        Assert.SkipWhen(
            string.IsNullOrEmpty(host) || string.IsNullOrEmpty(port),
            "needs COLONY_TEST_DB_HOST and " + portVar + " (make testdb-up)"
        );
        return (host!, int.Parse(port!, System.Globalization.CultureInfo.InvariantCulture));
    }

    private static string Seed(string cb) => $"""
        DELETE FROM sites WHERE codebase = '{cb}';
        DELETE FROM codebases WHERE name = '{cb}';
        INSERT INTO codebases (name, image, port, docroot, runtime)
            VALUES ('{cb}', 'img', 8080, '/app/wwwroot', 'dotnet');
        INSERT INTO sites (name, codebase, status) VALUES ('{cb}a', '{cb}', 'active'), ('{cb}b', '{cb}', 'installing');
        INSERT INTO domains (host, site, is_primary)
            VALUES ('{cb}a.ex', '{cb}a', 1), ('www.{cb}a.ex', '{cb}a', 0), ('{cb}b.ex', '{cb}b', 1);
        """;

    private async Task Check(ColonyOptions o, string cb)
    {
        var ct = TestContext.Current.CancellationToken;
        var r = new Registry(o with { Codebase = cb });
        Assert.Equal(cb + "a", await r.LookupAsync("www." + cb + "a.ex", false, ct));
        Assert.Null(await r.LookupAsync(cb + "b.ex", false, ct));
        Assert.Equal(cb + "b", await r.LookupAsync(cb + "b.ex", true, ct));
        Assert.Equal([cb + "a.ex"], await r.HostsAsync(ct));
        Assert.Null(await new Registry(o with { Codebase = "other" }).LookupAsync(cb + "a.ex", false, ct));

        secrets.Write("colony_registry_ro", "wrong");
        await Assert.ThrowsAsync<RegistryUnavailableException>(() => r.HostsAsync(ct));
        File.Delete(Path.Join(o.SecretsDir, "colony_registry_ro"));
        await Assert.ThrowsAsync<RegistryUnavailableException>(() => r.LookupAsync("x", false, ct));
    }

    [Fact]
    public async Task MariaDb()
    {
        var (host, port) = Server("COLONY_TEST_MARIADB_PORT");
        var cb = "net" + Convert.ToHexStringLower(System.Security.Cryptography.RandomNumberGenerator.GetBytes(4));
        await using var root = new MySqlConnection(
            $"Server={host};Port={port};User ID=root;Password=test;AllowUserVariables=true"
        );
        await root.OpenAsync(TestContext.Current.CancellationToken);
        var sql =
            "CREATE DATABASE IF NOT EXISTS colony; USE colony;"
            + string.Concat(
                Directory
                    .GetFiles(Migrations("mariadb"), "*.sql")
                    .Order(StringComparer.Ordinal)
                    .Select(File.ReadAllText)
            )
            + "CREATE USER IF NOT EXISTS colony_ro@'%' IDENTIFIED BY 'ro-pass';"
            + " ALTER USER colony_ro@'%' IDENTIFIED BY 'ro-pass';"
            + "GRANT SELECT ON colony.sites TO colony_ro@'%'; GRANT SELECT ON colony.domains TO colony_ro@'%';"
            + Seed(cb);
        await using (var cmd = new MySqlCommand(sql, root))
        {
            await cmd.ExecuteNonQueryAsync(TestContext.Current.CancellationToken);
        }
        await Check(secrets.Options() with { DbHost = host, DbPort = port }, cb);
    }

    [Fact]
    public async Task Postgres()
    {
        var (host, port) = Server("COLONY_TEST_POSTGRES_PORT");
        var cb = "net" + Convert.ToHexStringLower(System.Security.Cryptography.RandomNumberGenerator.GetBytes(4));
        var ct = TestContext.Current.CancellationToken;
        await using (var admin = new NpgsqlConnection($"Host={host};Port={port};Username=postgres;Password=test"))
        {
            await admin.OpenAsync(ct);
            await using var exists = new NpgsqlCommand("SELECT 1 FROM pg_database WHERE datname = 'colony'", admin);
            if (await exists.ExecuteScalarAsync(ct) is null)
            {
                await using var create = new NpgsqlCommand("CREATE DATABASE colony", admin);
                await create.ExecuteNonQueryAsync(ct);
            }
        }
        await using var root = new NpgsqlConnection(
            $"Host={host};Port={port};Username=postgres;Password=test;Database=colony"
        );
        await root.OpenAsync(ct);
        await using (
            var cmd = new NpgsqlCommand(
                string.Concat(
                    Directory
                        .GetFiles(Migrations("postgres"), "*.sql")
                        .Order(StringComparer.Ordinal)
                        .Select(File.ReadAllText)
                )
                    + "DO $$ BEGIN IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'colony_ro')"
                    + " THEN CREATE ROLE colony_ro LOGIN; END IF; END $$;"
                    + "ALTER ROLE colony_ro PASSWORD 'ro-pass'; GRANT SELECT ON sites, domains TO colony_ro;"
                    + Seed(cb),
                root
            )
        )
        {
            await cmd.ExecuteNonQueryAsync(ct);
        }
        await Check(secrets.Options(postgres: true) with { DbHost = host, DbPort = port }, cb);
    }
}
