using System.Net;
using Microsoft.AspNetCore.Builder;
using Microsoft.AspNetCore.Hosting;
using Microsoft.AspNetCore.Http;
using Microsoft.Extensions.Caching.Memory;
using Microsoft.Extensions.DependencyInjection;
using Microsoft.Extensions.FileProviders;

namespace Colony.Tests;

[Collection<ProcessEnvironment>]
public sealed class MiddlewareTests : IDisposable
{
    private readonly Secrets secrets = new();
    private readonly MemoryCache cache = new(new MemoryCacheOptions());

    public void Dispose()
    {
        secrets.Dispose();
        cache.Dispose();
    }

    private sealed class Env : IWebHostEnvironment
    {
        public string WebRootPath { get; set; } = "/app/wwwroot";
        public IFileProvider WebRootFileProvider { get; set; } = new NullFileProvider();
        public string ApplicationName { get; set; } = "t";
        public IFileProvider ContentRootFileProvider { get; set; } = new NullFileProvider();
        public string ContentRootPath { get; set; } = "/app";
        public string EnvironmentName { get; set; } = "Production";
    }

    private async Task<(DefaultHttpContext Ctx, ColonySite? Site)> Send(
        FakeRegistry r,
        string host,
        string path = "/",
        string? proto = null,
        string ip = "10.0.0.2",
        Env? env = null
    )
    {
        var ctx = new DefaultHttpContext();
        ctx.Request.Scheme = "http";
        ctx.Request.Host = new HostString(host);
        ctx.Request.Path = path;
        ctx.Connection.RemoteIpAddress = IPAddress.Parse(ip);
        if (proto is not null)
        {
            ctx.Request.Headers["X-Forwarded-Proto"] = proto;
        }
        ctx.Response.Body = new MemoryStream();
        ColonySite? seen = null;
        var mw = new ColonyMiddleware(
            c =>
            {
                seen = c.GetColonySite();
                Assert.Equal(proto == "https" && ip == "10.0.0.2" ? "https" : "http", c.Request.Scheme);
                return Task.CompletedTask;
            },
            secrets.Options(),
            r,
            cache,
            env ?? new Env()
        );
        await mw.InvokeAsync(ctx);
        return (ctx, seen);
    }

    private static string Body(HttpContext ctx)
    {
        ctx.Response.Body.Position = 0;
        using var r = new StreamReader(ctx.Response.Body);
        return r.ReadToEnd();
    }

    [Fact]
    public async Task Serves()
    {
        var r = new FakeRegistry(new() { ["a.ex"] = "a" });
        var (ctx, site) = await Send(r, "A.ex:8080", proto: "https");
        Assert.Equal(200, ctx.Response.StatusCode);
        Assert.Equal("a", site?.Name);
        Assert.Equal("/app/wwwroot/files/a", site?.FilesPath);
        // Cached: a second request does not ask the registry.
        await Send(r, "a.ex", proto: "https", ip: "8.8.8.8");
        Assert.Single(r.Lookups);
        Assert.Equal(("a.ex", false), r.Lookups[0]);
        var (_, s2) = await Send(
            new FakeRegistry(new() { ["b.ex"] = "b" }),
            "b.ex",
            env: new Env { WebRootPath = null!, ContentRootPath = "/c" }
        );
        Assert.Equal("/c/wwwroot/files/b", s2?.FilesPath);
    }

    [Fact]
    public async Task Rejects()
    {
        var r = new FakeRegistry([]);
        var (ctx, site) = await Send(r, "z.ex");
        Assert.Equal((404, "Unknown site.\n"), (ctx.Response.StatusCode, Body(ctx)));
        Assert.Null(site);
        await Send(r, "z.ex");
        Assert.Single(r.Lookups); // misses are cached too
        Assert.Equal(404, (await Send(r, "_bad_")).Ctx.Response.StatusCode);
        Assert.Single(r.Lookups);

        var (down, _) = await Send(new FakeRegistry([], down: true), "y.ex");
        Assert.Equal((503, "Registry unavailable.\n"), (down.Response.StatusCode, Body(down)));

        var (health, _) = await Send(new FakeRegistry([], down: true), "y.ex", "/_colony/health");
        Assert.Equal((200, "ok\n"), (health.Response.StatusCode, Body(health)));
        await Assert.ThrowsAsync<ArgumentNullException>(() =>
            new ColonyMiddleware(_ => Task.CompletedTask, secrets.Options(), r, cache, new Env()).InvokeAsync(null!)
        );
    }

    [Fact]
    public void Wiring()
    {
        var o = secrets.Options();
        using var sp = new ServiceCollection().AddColony(o).BuildServiceProvider();
        Assert.Same(o, sp.GetRequiredService<ColonyOptions>());
        Assert.NotNull(sp.GetRequiredService<Registry>());
        Assert.NotNull(sp.GetRequiredService<IMemoryCache>());
        Environment.SetEnvironmentVariable("COLONY_CODEBASE", "envcb");
        using var sp2 = new ServiceCollection().AddColony().BuildServiceProvider();
        Environment.SetEnvironmentVariable("COLONY_CODEBASE", null);
        Assert.Equal("envcb", sp2.GetRequiredService<ColonyOptions>().Codebase);

        var app = new ApplicationBuilder(sp);
        Assert.Same(app, app.UseColony());
        Assert.Throws<ColonyException>(() => new DefaultHttpContext().GetColonySite());
        Assert.Throws<ArgumentNullException>(() => ColonyExtensions.GetColonySite(null!));
    }
}
