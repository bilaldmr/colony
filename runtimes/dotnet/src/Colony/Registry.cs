using System.Data.Common;
using MySqlConnector;
using Npgsql;

namespace Colony;

/// <summary>The registry could not be read; the message never holds the connection details.</summary>
public sealed class RegistryUnavailableException : Exception
{
    /// <summary>Creates the exception.</summary>
    public RegistryUnavailableException()
        : base("Registry unavailable.") { }

    /// <summary>Creates the exception with a message.</summary>
    public RegistryUnavailableException(string message)
        : base(message) { }

    /// <summary>Creates the exception with a message and a cause.</summary>
    public RegistryUnavailableException(string message, Exception inner)
        : base(message, inner) { }
}

/// <summary>
/// The Colony registry (database colony), read as colony_ro: which site a
/// host serves, and the primary hosts of the codebase's active sites.
/// </summary>
public class Registry(ColonyOptions options)
{
    /// <summary>Opens a connection to the registry.</summary>
    /// <exception cref="RegistryUnavailableException">The secret is missing or the server unreachable.</exception>
    private async Task<DbConnection> OpenAsync(CancellationToken ct)
    {
        DbConnection conn;
        try
        {
            var password = options.Secret("colony_registry_ro");
            conn = options.Postgres
                ? new NpgsqlConnection(Databases.Postgres(options, "colony", "colony_ro", password))
                : new MySqlConnection(Databases.MySql(options, "colony", "colony_ro", password));
        }
        catch (ColonyException e)
        {
            throw new RegistryUnavailableException("Registry unavailable.", e);
        }
        try
        {
            await conn.OpenAsync(ct);
            return conn;
        }
        catch (DbException e)
        {
            await conn.DisposeAsync();
            throw new RegistryUnavailableException("Registry unavailable.", e);
        }
    }

    /// <summary>
    /// The site serving <paramref name="host"/> in the codebase, or null. The CLI also serves installing sites.
    /// </summary>
    public virtual async Task<string?> LookupAsync(string host, bool cli, CancellationToken ct = default)
    {
        await using var conn = await OpenAsync(ct);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText =
            "SELECT s.name FROM domains d JOIN sites s ON s.name = d.site"
            + " WHERE d.host = @host AND s.codebase = @cb AND s.status IN ('active'"
            + (cli ? ", 'installing')" : ")");
        Add(cmd, "@host", host);
        Add(cmd, "@cb", options.Codebase);
        return await cmd.ExecuteScalarAsync(ct) as string;
    }

    /// <summary>The primary hosts of the codebase's active sites, in order.</summary>
    public virtual async Task<IReadOnlyList<string>> HostsAsync(CancellationToken ct = default)
    {
        await using var conn = await OpenAsync(ct);
        await using var cmd = conn.CreateCommand();
        cmd.CommandText =
            "SELECT d.host FROM domains d JOIN sites s ON s.name = d.site"
            + " WHERE s.codebase = @cb AND s.status = 'active' AND d.is_primary = 1 ORDER BY d.host";
        Add(cmd, "@cb", options.Codebase);
        var hosts = new List<string>();
        await using var r = await cmd.ExecuteReaderAsync(ct);
        while (await r.ReadAsync(ct))
        {
            hosts.Add(r.GetString(0));
        }
        return hosts;
    }

    private static void Add(DbCommand cmd, string name, string value)
    {
        var p = cmd.CreateParameter();
        p.ParameterName = name;
        p.Value = value;
        cmd.Parameters.Add(p);
    }
}

/// <summary>Connection strings for the colony's engine.</summary>
internal static class Databases
{
    /// <summary>A MariaDB connection string; with a CA bundle, TLS that verifies the server.</summary>
    public static string MySql(ColonyOptions o, string database, string user, string password)
    {
        var b = new MySqlConnectionStringBuilder
        {
            Server = o.DbHost,
            Port = (uint)o.DbPort,
            Database = database,
            UserID = user,
            Password = password,
            SslMode = o.DbCa.Length > 0 ? MySqlSslMode.VerifyFull : MySqlSslMode.Preferred,
        };
        if (o.DbCa.Length > 0)
        {
            b.SslCa = o.DbCa;
        }
        return b.ConnectionString;
    }

    /// <summary>A PostgreSQL connection string; with a CA bundle, TLS that verifies the server.</summary>
    public static string Postgres(ColonyOptions o, string database, string user, string password)
    {
        var b = new NpgsqlConnectionStringBuilder
        {
            Host = o.DbHost,
            Port = o.DbPort,
            Database = database,
            Username = user,
            Password = password,
            SslMode = o.DbCa.Length > 0 ? SslMode.VerifyFull : SslMode.Prefer,
        };
        if (o.DbCa.Length > 0)
        {
            b.RootCertificate = o.DbCa;
        }
        return b.ConnectionString;
    }
}
