namespace Colony;

/// <summary>
/// A colony-app verb: runs against <paramref name="site"/> with the arguments after the verb; returns the exit code.
/// </summary>
public delegate Task<int> ColonyVerb(ColonySite site, IReadOnlyList<string> args, CancellationToken ct);

/// <summary>
/// The colony-app command line, which Colony runs as jobs and in the cron loop:
/// <c>colony-app hosts</c> and <c>colony-app --url=https://HOST VERB [ARGS...]</c>.
/// Colony runs the verbs install (--title=, --admin-password=), migrate,
/// cache-clear and cron; the application provides them.
/// </summary>
public sealed class ColonyCli(
    ColonyOptions options,
    Registry registry,
    string webRoot,
    TextWriter stdout,
    TextWriter stderr
)
{
    private const string Usage = "Usage: colony-app hosts | colony-app --url=https://HOST VERB [ARGS...]\n";

    /// <summary>Whether <paramref name="args"/> are a colony-app command rather than the web server's.</summary>
    public static bool IsCommand(IReadOnlyList<string> args)
    {
        ArgumentNullException.ThrowIfNull(args);
        return args.Count > 0 && (args[0] == "hosts" || args[0].StartsWith("--url=", StringComparison.Ordinal));
    }

    /// <summary>Runs <paramref name="args"/> with the environment's options, the console and ./wwwroot.</summary>
    public static Task<int> MainAsync(
        IReadOnlyList<string> args,
        IReadOnlyDictionary<string, ColonyVerb> verbs,
        CancellationToken ct = default
    )
    {
        var options = ColonyOptions.FromEnvironment();
        return new ColonyCli(
            options,
            new Registry(options),
            Path.Join(Directory.GetCurrentDirectory(), "wwwroot"),
            Console.Out,
            Console.Error
        ).RunAsync(args, verbs, ct);
    }

    /// <summary>Runs <paramref name="args"/>; returns the exit code (2 for usage errors).</summary>
    public async Task<int> RunAsync(
        IReadOnlyList<string> args,
        IReadOnlyDictionary<string, ColonyVerb> verbs,
        CancellationToken ct = default
    )
    {
        ArgumentNullException.ThrowIfNull(args);
        ArgumentNullException.ThrowIfNull(verbs);
        try
        {
            if (args.Count == 1 && args[0] == "hosts")
            {
                foreach (var h in await registry.HostsAsync(ct))
                {
                    await stdout.WriteAsync((h + "\n").AsMemory(), ct);
                }
                return 0;
            }
            if (
                args.Count < 2
                || !args[0].StartsWith("--url=", StringComparison.Ordinal)
                || !Uri.TryCreate(args[0]["--url=".Length..], UriKind.Absolute, out var url)
            )
            {
                await stderr.WriteAsync((Usage).AsMemory(), ct);
                return 2;
            }
            if (!verbs.TryGetValue(args[1], out var verb))
            {
                await stderr.WriteAsync(("Unknown command " + args[1] + ".\n").AsMemory(), ct);
                return 2;
            }
            var host = Hosts.Normalize(url.Host);
            var name = host.Length > 0 ? await registry.LookupAsync(host, true, ct) : null;
            if (name is null)
            {
                await stderr.WriteAsync(("Unknown site.\n").AsMemory(), ct);
                return 1;
            }
            return await verb(ColonySite.Create(options, name, host, webRoot), args.Skip(2).ToList(), ct);
        }
        catch (RegistryUnavailableException)
        {
            await stderr.WriteAsync(("Registry unavailable.\n").AsMemory(), ct);
            return 1;
        }
    }
}
