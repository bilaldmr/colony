namespace Colony.Tests;

[Collection<ProcessEnvironment>]
public sealed class CliTests : IDisposable
{
    private readonly Secrets secrets = new();
    private readonly StringWriter stdout = new();
    private readonly StringWriter stderr = new();

    public void Dispose()
    {
        secrets.Dispose();
        stdout.Dispose();
        stderr.Dispose();
    }

    private ColonyCli Cli(FakeRegistry r) => new(secrets.Options(), r, "/w", stdout, stderr);

    private static readonly Dictionary<string, ColonyVerb> Verbs = new()
    {
        ["migrate"] = (site, args, _) =>
            Task.FromResult(site.Name == "a" && args.Count == 1 && args[0] == "-v" ? 0 : 9),
        ["fail"] = (_, _, _) => throw new RegistryUnavailableException(),
    };

    [Theory]
    [InlineData(new[] { "hosts" }, true)]
    [InlineData(new[] { "--url=https://a", "x" }, true)]
    [InlineData(new[] { "--urls", "http://*:8080" }, false)]
    [InlineData(new string[0], false)]
    public void IsCommand(string[] args, bool want) => Assert.Equal(want, ColonyCli.IsCommand(args));

    [Fact]
    public async Task Hosts()
    {
        Assert.Equal(
            0,
            await Cli(new FakeRegistry(new() { ["b.ex"] = "b", ["a.ex"] = "a" }))
                .RunAsync(["hosts"], Verbs, TestContext.Current.CancellationToken)
        );
        Assert.Equal("a.ex\nb.ex\n", stdout.ToString());
    }

    [Fact]
    public async Task Verb()
    {
        var r = new FakeRegistry(new() { ["a.ex"] = "a" });
        var ct = TestContext.Current.CancellationToken;
        Assert.Equal(0, await Cli(r).RunAsync(["--url=https://A.ex", "migrate", "-v"], Verbs, ct));
        Assert.Equal(("a.ex", true), r.Lookups[0]);
        Assert.Equal(9, await Cli(r).RunAsync(["--url=https://a.ex", "migrate"], Verbs, ct));
        Assert.Equal(1, await Cli(r).RunAsync(["--url=https://z.ex", "migrate"], Verbs, ct));
        Assert.Equal(1, await Cli(r).RunAsync(["--url=https://a.ex", "fail"], Verbs, ct));
        Assert.Equal("Unknown site.\nRegistry unavailable.\n", stderr.ToString());
    }

    [Fact]
    public async Task Usage()
    {
        var r = new FakeRegistry([]);
        var ct = TestContext.Current.CancellationToken;
        Assert.Equal(2, await Cli(r).RunAsync(["--url=https://a.ex"], Verbs, ct));
        Assert.Equal(2, await Cli(r).RunAsync(["x", "migrate"], Verbs, ct));
        Assert.Equal(2, await Cli(r).RunAsync(["--url=nope", "migrate"], Verbs, ct));
        Assert.Equal(2, await Cli(r).RunAsync(["--url=https://a.ex", "nope"], Verbs, ct));
        Assert.Equal(1, await Cli(r).RunAsync(["--url=https://_/", "migrate"], Verbs, ct));
        Assert.Equal(1, await Cli(new FakeRegistry([], down: true)).RunAsync(["hosts"], Verbs, ct));
        Assert.Contains("Unknown command nope.", stderr.ToString(), StringComparison.Ordinal);
        Assert.Throws<ArgumentNullException>(() => ColonyCli.IsCommand(null!));
        await Assert.ThrowsAsync<ArgumentNullException>(() => Cli(r).RunAsync(null!, Verbs, ct));
        await Assert.ThrowsAsync<ArgumentNullException>(() => Cli(r).RunAsync([], null!, ct));
    }

    [Fact]
    public async Task MainAsync()
    {
        Environment.SetEnvironmentVariable("COLONY_CODEBASE", "cb");
        Environment.SetEnvironmentVariable("COLONY_SECRETS_DIR", secrets.Dir);
        try
        {
            // The registry is unreachable (no secret): exit 1.
            File.Delete(Path.Join(secrets.Dir, "colony_registry_ro"));
            Assert.Equal(1, await ColonyCli.MainAsync(["hosts"], Verbs, TestContext.Current.CancellationToken));
        }
        finally
        {
            Environment.SetEnvironmentVariable("COLONY_CODEBASE", null);
            Environment.SetEnvironmentVariable("COLONY_SECRETS_DIR", null);
        }
    }
}
