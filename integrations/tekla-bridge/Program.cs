using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Net;
using System.Text;
using System.Text.Json;
using Tekla.Structures.Model;
using TeklaUI = Tekla.Structures.Model.UI;

namespace PanelTracker.TeklaBridge
{
    internal sealed class StatusItem { public string Panel { get; set; } public string Status { get; set; } }
    internal sealed class SyncRequest { public string Mode { get; set; } public List<StatusItem> Items { get; set; } }
    internal sealed class ClearRequest { public List<string> Panels { get; set; } }

    internal static class Program
    {
        private const string Uda = "PT_STATUS"; // must be declared in objects.inp
        private static readonly JsonSerializerOptions Json = new JsonSerializerOptions
        { PropertyNameCaseInsensitive = true, PropertyNamingPolicy = JsonNamingPolicy.CamelCase };

        private static void Main()
        {
            var model = new Model();
            var http = new HttpListener();
            http.Prefixes.Add("http://127.0.0.1:47800/");
            http.Start();
            Console.WriteLine("Tekla bridge on http://127.0.0.1:47800");
            while (true) // single thread on purpose: the Tekla Open API is not thread-safe
            {
                var ctx = http.GetContext();
                try { Handle(ctx, model); }
                catch (Exception ex) { Reply(ctx, 500, new { error = ex.Message }); }
            }
        }

        private static void Handle(HttpListenerContext ctx, Model model)
        {
            if (!model.GetConnectionStatus()) { Reply(ctx, 503, new { error = "Tekla model is not open" }); return; }
            switch (ctx.Request.Url.AbsolutePath)
            {
                case "/ping": Reply(ctx, 200, new { ok = true }); break;
                case "/status/sync":
                {
                    var req = Read<SyncRequest>(ctx);
                    Reply(ctx, 200, new { updated = Apply(model, req.Items, req.Mode == "update") });
                    break;
                }
                case "/status/clear":
                {
                    var req = Read<ClearRequest>(ctx);
                    var items = req.Panels.Select(p => new StatusItem { Panel = p, Status = "" }).ToList();
                    Reply(ctx, 200, new { updated = Apply(model, items, true) });
                    break;
                }
                case "/groups": Reply(ctx, 200, new { panels = Selected() }); break;
                default: Reply(ctx, 404, new { error = "unknown route" }); break;
            }
        }

        // Writes the status into a UDA on the assembly whose mark (ASSEMBLY_POS) equals the panel number.
        private static int Apply(Model model, List<StatusItem> items, bool overwrite)
        {
            var wanted = new Dictionary<string, string>(StringComparer.OrdinalIgnoreCase);
            foreach (var i in items) wanted[i.Panel] = i.Status;

            int updated = 0;
            var en = model.GetModelObjectSelector().GetAllObjectsWithType(ModelObject.ModelObjectEnum.ASSEMBLY);
            while (en.MoveNext())
            {
                var asm = en.Current as Assembly;
                if (asm == null) continue;
                string pos = string.Empty;
                asm.GetReportProperty("ASSEMBLY_POS", ref pos);
                string status;
                if (!wanted.TryGetValue(pos, out status)) continue;
                string current = string.Empty;
                asm.GetUserProperty(Uda, ref current);
                if (!overwrite && !string.IsNullOrEmpty(current)) continue;
                if (asm.SetUserProperty(Uda, status) && asm.Modify()) updated++;
            }
            model.CommitChanges();
            return updated;
        }

        // "Read Groups": panels of the objects currently selected in the Tekla UI.
        private static List<string> Selected()
        {
            var result = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
            var en = new TeklaUI.ModelObjectSelector().GetSelectedObjects();
            while (en.MoveNext())
            {
                var asm = en.Current as Assembly ?? (en.Current as Part)?.GetAssembly();
                if (asm == null) continue;
                string pos = string.Empty;
                asm.GetReportProperty("ASSEMBLY_POS", ref pos);
                if (pos.Length > 0) result.Add(pos);
            }
            return result.ToList();
        }

        private static T Read<T>(HttpListenerContext ctx)
        {
            using (var r = new StreamReader(ctx.Request.InputStream, Encoding.UTF8))
                return JsonSerializer.Deserialize<T>(r.ReadToEnd(), Json);
        }

        private static void Reply(HttpListenerContext ctx, int code, object body)
        {
            var bytes = JsonSerializer.SerializeToUtf8Bytes(body, Json);
            ctx.Response.StatusCode = code;
            ctx.Response.ContentType = "application/json";
            ctx.Response.OutputStream.Write(bytes, 0, bytes.Length);
            ctx.Response.Close();
        }
    }
}
