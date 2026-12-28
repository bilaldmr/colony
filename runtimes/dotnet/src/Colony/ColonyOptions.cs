namespace Colony;

/// <summary>
/// What Colony tells the containers, from the environment of the codebase's
/// services (names match internal/kernel/container.go in the Colony CLI).
/// </summary>
public sealed record ColonyOptions
{
    /// <summary>The codebase this service runs (COLONY_CODEBASE).</summary>
    public required string Codebase { get; init; }

    /// <summary>Database host (COLONY_DB_HOST, default db).</summary>
    public string DbHost { get; init; } = "db";

    /// <summary>Database port (COLONY_DB_PORT, default the engine's).</summary>
    public int DbPort { get; init; }

    /// <summary>True for PostgreSQL (COLONY_DB_DRIVER=pgsql), false for MariaDB.</summary>
    public bool Postgres { get; init; }

    /// <summary>CA bundle of a managed database (COLONY_DB_CA), or empty.</summary>
    public string DbCa { get; init; } = "";

    /// <summary>
    /// Directory of the mounted secrets, Swarm secrets or Kubernetes Secrets
    /// (COLONY_SECRETS_DIR, default /run/secrets).
    /// </summary>
    public string SecretsDir { get; init; } = "/run/secrets";

    /// <summary>Directory of the sites' temporary directories (COLONY_TEMP_DIR), or empty.</summary>
    public string TempDir { get; init; } = "";

    /// <summary>Reads the options from env (the process environment by default).</summary>
    /// <exception cref="ColonyException">COLONY_CODEBASE is missing.</exception>
    public static ColonyOptions FromEnvironment(Func<string, string?>? env = null)
    {
        env ??= Environment.GetEnvironmentVariable;
        string Get(string name, string fallback) => env(name) is { Length: > 0 } v ? v : fallback;
        var codebase = Get("COLONY_CODEBASE", "");
        if (codebase.Length == 0)
        {
            throw new ColonyException("COLONY_CODEBASE is required");
        }
        var postgres = Get("COLONY_DB_DRIVER", "mysql") == "pgsql";
        return new ColonyOptions
        {
            Codebase = codebase,
            DbHost = Get("COLONY_DB_HOST", "db"),
            DbPort =
                int.TryParse(Get("COLONY_DB_PORT", ""), out var port) ? port
                : postgres ? 5432
                : 3306,
            Postgres = postgres,
            DbCa = Get("COLONY_DB_CA", ""),
            SecretsDir = Get("COLONY_SECRETS_DIR", "/run/secrets"),
            TempDir = Get("COLONY_TEMP_DIR", ""),
        };
    }

    /// <summary>A mounted secret without its trailing newline.</summary>
    /// <exception cref="ColonyException">The secret is missing or empty.</exception>
    public string Secret(string name)
    {
        var path = Path.Join(SecretsDir, name);
        var value = File.Exists(path) ? File.ReadAllText(path).TrimEnd('\r', '\n') : "";
        return value.Length > 0 ? value : throw new ColonyException("Colony secret " + name + " is missing or empty.");
    }

    /// <summary>
    /// Application secret <paramref name="name"/> (colony secret set) of
    /// <paramref name="site"/>, falling back to the codebase-wide one; null
    /// if neither is set. The value is returned as stored.
    /// </summary>
    public string? AppSecret(string site, string name)
    {
        foreach (var scope in new[] { site, "_" })
        {
            var path = Path.Join(SecretsDir, "colony_app." + scope + "." + name);
            if (File.Exists(path))
            {
                return File.ReadAllText(path);
            }
        }
        return null;
    }
}

/// <summary>A Colony setup error: a missing variable or secret, an unknown site.</summary>
public sealed class ColonyException : Exception
{
    /// <summary>Creates the exception.</summary>
    public ColonyException() { }

    /// <summary>Creates the exception with a message.</summary>
    public ColonyException(string message)
        : base(message) { }

    /// <summary>Creates the exception with a message and a cause.</summary>
    public ColonyException(string message, Exception inner)
        : base(message, inner) { }
}
