using System.Security.Cryptography;
using System.Text;

namespace Colony;

/// <summary>
/// The site a request or a colony-app command serves: its database and
/// directories. Every site of a codebase runs the same code; nothing else
/// tells them apart.
/// </summary>
public sealed record ColonySite
{
    /// <summary>The site's name.</summary>
    public required string Name { get; init; }

    /// <summary>The host of the request (or of --url).</summary>
    public required string Host { get; init; }

    /// <summary>The site's database: site_&lt;name&gt;, as the codebase's user.</summary>
    public required string ConnectionString { get; init; }

    /// <summary>True for PostgreSQL, false for MariaDB.</summary>
    public required bool Postgres { get; init; }

    /// <summary>
    /// Public files, on disk: &lt;web root&gt;/files/&lt;site&gt;. Their URL
    /// is /files/... on every site: Traefik rewrites it to the site's
    /// directory, so a clone serves its own files.
    /// </summary>
    public required string FilesPath { get; init; }

    /// <summary>Private files, never served: /var/www/private/&lt;site&gt;.</summary>
    public required string PrivatePath { get; init; }

    /// <summary>Temporary files, on the host: &lt;COLONY_TEMP_DIR&gt;/&lt;site&gt; (the system's without it).</summary>
    public required string TempPath { get; init; }

    /// <summary>32 bytes per site from the codebase's secret: for cookies, tokens and data protection.</summary>
    public required ReadOnlyMemory<byte> Key { get; init; }

    /// <summary>
    /// Builds site <paramref name="name"/> served as <paramref name="host"/>,
    /// with public files under <paramref name="webRoot"/>.
    /// </summary>
    /// <exception cref="ColonyException">A codebase secret is missing.</exception>
    public static ColonySite Create(ColonyOptions options, string name, string host, string webRoot)
    {
        ArgumentNullException.ThrowIfNull(options);
        ArgumentNullException.ThrowIfNull(name);
        var cb = options.Codebase;
        var db = "site_" + name.Replace('-', '_');
        var user = "cb_" + cb.Replace('-', '_');
        var password = options.Secret("colony_cb_" + cb + "_db");
        var salt = options.Secret("colony_cb_" + cb + "_salt");
        return new ColonySite
        {
            Name = name,
            Host = host,
            Postgres = options.Postgres,
            ConnectionString = options.Postgres
                ? Databases.Postgres(options, db, user, password)
                : Databases.MySql(options, db, user, password),
            FilesPath = Path.Join(webRoot, "files", name),
            PrivatePath = Path.Join("/var/www/private", name),
            TempPath = Path.Join(options.TempDir.Length > 0 ? options.TempDir : Path.GetTempPath(), name),
            Key = SHA256.HashData(Encoding.UTF8.GetBytes(salt + "\0" + name)),
        };
    }
}
