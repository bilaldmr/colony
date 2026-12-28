namespace Colony.Tests;

/// <summary>
/// Tests that set process environment variables (COLONY_CODEBASE...): one at a
/// time, never beside each other.
/// </summary>
[CollectionDefinition(DisableParallelization = true)]
[System.Diagnostics.CodeAnalysis.SuppressMessage(
    "Maintainability",
    "CA1515",
    Justification = "xUnit requires collection definitions to be public (xUnit1027)."
)]
public sealed class ProcessEnvironment;

/// <summary>A temporary secrets directory with the codebase "cb"'s secrets.</summary>
internal sealed class Secrets : IDisposable
{
    public string Dir { get; } = Directory.CreateTempSubdirectory("colony-").FullName;

    public Secrets()
    {
        Write("colony_cb_cb_db", "db-pass\n");
        Write("colony_cb_cb_salt", "salt\n");
        Write("colony_registry_ro", "ro-pass\n");
    }

    public void Write(string name, string value) => File.WriteAllText(Path.Join(Dir, name), value);

    public ColonyOptions Options(bool postgres = false, string ca = "") =>
        new()
        {
            Codebase = "cb",
            SecretsDir = Dir,
            Postgres = postgres,
            DbPort = postgres ? 5432 : 3306,
            DbCa = ca,
        };

    public void Dispose() => Directory.Delete(Dir, true);
}

/// <summary>A registry answering from memory, or failing.</summary>
internal sealed class FakeRegistry(Dictionary<string, string> sites, bool down = false)
    : Registry(new ColonyOptions { Codebase = "cb" })
{
    public List<(string Host, bool Cli)> Lookups { get; } = [];

    public override Task<string?> LookupAsync(string host, bool cli, CancellationToken ct = default)
    {
        Lookups.Add((host, cli));
        return down ? throw new RegistryUnavailableException() : Task.FromResult(sites.GetValueOrDefault(host));
    }

    public override Task<IReadOnlyList<string>> HostsAsync(CancellationToken ct = default) =>
        down
            ? throw new RegistryUnavailableException()
            : Task.FromResult<IReadOnlyList<string>>([.. sites.Keys.Order(StringComparer.Ordinal)]);
}
