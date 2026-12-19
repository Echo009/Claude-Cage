using System.Collections.Specialized;
using System.Drawing.Imaging;
using System.Runtime.InteropServices;
using System.Security.Cryptography;
using System.Text.Json;

namespace Cage.Windows;

internal static class SharedClipboard
{
    private static int generation;
    private static CancellationTokenSource sends = new();
    private static readonly Dictionary<string, string[]> copies = new();
    private static readonly List<string[]> readers = new();
    private static readonly HashSet<string> pending = new();
    private static readonly System.Windows.Forms.Timer timer = new() { Interval = 1000 };
    private static bool watching, loaded, collecting;
    private static string? lastImageDigest;

    // Windows clipboard locks briefly during Clipboard History, Snipping Tool,
    // or remote-desktop sync; retry ExternalException instead of aborting sync.
    internal static T WithRetry<T>(Func<T> operation)
    {
        for (var attempt = 0; ; attempt++)
        {
            try { return operation(); }
            catch (ExternalException) when (attempt < 5) { Thread.Sleep(15 + attempt * 10); }
        }
    }

    internal static void WithRetry(Action operation) =>
        WithRetry(() => { operation(); return true; });

    // WinForms waits for OLE when another application holds the clipboard.
    // Only start a reader for a changed selection or an explicit read. Materialize
    // the contents on that STA so no clipboard or image object crosses threads.
    internal static Task<T> ReadOnSta<T>(Func<T> read, CancellationToken token)
    {
        token.ThrowIfCancellationRequested();
        var completion = new TaskCompletionSource<T>(TaskCreationOptions.RunContinuationsAsynchronously);
        var thread = new Thread(() =>
        {
            try { completion.SetResult(read()); }
            catch (Exception error) { completion.SetException(error); }
        }) { IsBackground = true };
        thread.SetApartmentState(ApartmentState.STA);
        thread.Start();
        return completion.Task.WaitAsync(token);
    }

    internal sealed record Selection(string? Text = null, string[]? Files = null, string? Png = null, string? Digest = null);

    private static string[]? FileList(IDataObject? data)
    {
        if (data == null || !data.GetDataPresent(DataFormats.FileDrop)) return null;
        if (data.TryGetData<string[]>(DataFormats.FileDrop, autoConvert: true, out var paths) && paths.Length != 0)
            return paths;
        throw new IOException("剪贴板尚未同步，请重新复制后重试");
    }

    private static Selection? Capture(IDataObject? data, bool digest)
    {
        // The STA may start after the original revision was checked. Refuse
        // the marked data object before requesting any of its representations.
        if (data?.GetDataPresent(LocalPathFormat, autoConvert: false) == true) return null;
        if (FileList(data) is { } files) return new(Files: files);
        if (RichText(data) is { } rich) return new(Text: rich);
        if (data != null && PngBytes(data) is { } bytes)
        {
            if (bytes.Length > 20 * 1024 * 1024) throw new IOException("图片不能超过 20 MB");
            using var input = new MemoryStream(bytes, writable: false);
            using var image = Image.FromStream(input);
            if ((long)image.Width * image.Height > 40_000_000) throw new IOException("图片不能超过 4000 万像素");
            return new(Png: Convert.ToBase64String(bytes), Digest: digest ? ComputeImageDigest(image) : null);
        }
        return new(Text: data != null && data.TryGetData<string>(DataFormats.UnicodeText, autoConvert: true, out var text) ? text : "");
    }

    // A real clear is a selection containing empty text. A locked
    // or protected clipboard must be retried without sending a clear.
    internal static async Task<Selection?> ReadContent(Func<IDataObject?> source, CancellationToken token, bool digest = false)
    {
        try { return await ReadOnSta(() => Capture(source(), digest), token); }
        catch (ExternalException error) when (error.ErrorCode == unchecked((int)0x800401D0)) // CLIPBRD_E_CANT_OPEN
        {
            return null;
        }
    }

    private static byte[]? PngBytes(IDataObject data)
    {
        if (data.GetDataPresent("PNG", autoConvert: false))
        {
            var raw = data.GetData("PNG", autoConvert: false);
            if (raw is MemoryStream stream && stream.Length > 0) return stream.ToArray();
            if (raw is byte[] buffer && buffer.Length > 0) return buffer;
        }
        if (!data.TryGetData<Image>(DataFormats.Bitmap, autoConvert: true, out var image)) return null;
        using (image)
        {
            if ((long)image.Width * image.Height > 40_000_000) throw new IOException("图片不能超过 4000 万像素");
            using var output = new MemoryStream();
            image.Save(output, ImageFormat.Png);
            return output.ToArray();
        }
    }

    // Hash dimensions and RGB pixels so an external clipboard manager (e.g.
    // remote desktop software) rewriting the same image as CF_DIB/PNG does not
    // trigger an endless clipboard ownership loop.
    private static string ComputeImageDigest(Image image)
    {
        var ownsBitmap = image is not Bitmap;
        var bitmap = image as Bitmap ?? new Bitmap(image);
        try
        {
            var rect = new Rectangle(0, 0, bitmap.Width, bitmap.Height);
            var data = bitmap.LockBits(rect, ImageLockMode.ReadOnly, PixelFormat.Format24bppRgb);
            try
            {
                using var hash = IncrementalHash.CreateHash(HashAlgorithmName.SHA256);
                Span<byte> dims = stackalloc byte[8];
                BitConverter.TryWriteBytes(dims[..4], bitmap.Width);
                BitConverter.TryWriteBytes(dims[4..], bitmap.Height);
                hash.AppendData(dims);
                var rowBytes = bitmap.Width * 3;
                var row = new byte[rowBytes];
                for (var y = 0; y < bitmap.Height; y++)
                {
                    Marshal.Copy(IntPtr.Add(data.Scan0, y * data.Stride), row, 0, rowBytes);
                    hash.AppendData(row);
                }
                return Convert.ToHexString(hash.GetHashAndReset());
            }
            finally { bitmap.UnlockBits(data); }
        }
        finally
        {
            if (ownsBitmap) bitmap.Dispose();
        }
    }

    public static void Cancel()
    {
        generation++;
        var canceled = sends; sends = new();
        canceled.Cancel(); canceled.Dispose();
    }
    [DllImport("user32.dll")]
    private static extern uint GetClipboardSequenceNumber();
    [DllImport("user32.dll", CharSet = CharSet.Unicode)]
    private static extern uint RegisterClipboardFormat(string name);
    [DllImport("user32.dll")]
    private static extern bool IsClipboardFormatAvailable(uint format);
    [DllImport("user32.dll")]
    private static extern bool OpenClipboard(nint owner);
    [DllImport("user32.dll")]
    private static extern bool CloseClipboard();
    [DllImport("user32.dll")]
    private static extern bool EmptyClipboard();
    [DllImport("user32.dll")]
    private static extern nint SetClipboardData(uint format, nint memory);
    [DllImport("kernel32.dll")]
    private static extern nint GlobalAlloc(uint flags, nuint bytes);
    [DllImport("kernel32.dll")]
    private static extern nint GlobalLock(nint memory);
    [DllImport("kernel32.dll")]
    private static extern bool GlobalUnlock(nint memory);
    [DllImport("kernel32.dll")]
    private static extern nint GlobalFree(nint memory);

    internal const string LocalPathFormat = "Cage.LocalFilePath";
    private static readonly uint localPath = RegisterClipboardFormat(LocalPathFormat);
    private static readonly uint excludeHistory = RegisterClipboardFormat("ExcludeClipboardContentFromMonitorProcessing");

    private static void Publish(uint format, byte[] bytes)
    {
        const uint movable = 2;
        var memory = GlobalAlloc(movable, (nuint)bytes.Length);
        if (memory == 0) throw new OutOfMemoryException();
        try
        {
            var address = GlobalLock(memory);
            if (address == 0) throw new IOException("剪贴板写入失败");
            try { Marshal.Copy(bytes, 0, address, bytes.Length); }
            finally { GlobalUnlock(memory); }
            if (SetClipboardData(format, memory) == 0) throw new IOException("剪贴板写入失败");
            memory = 0; // On success the system owns this handle.
        }
        finally { if (memory != 0) GlobalFree(memory); }
    }

    internal static void WriteLocalPath(nint owner, string path)
    {
        if (owner == 0 || path.Length == 0 || localPath == 0 || excludeHistory == 0)
            throw new IOException("剪贴板写入失败");
        WithRetry(() => { if (!OpenClipboard(owner)) throw new ExternalException("剪贴板写入失败"); });
        try
        {
            // Publish the marker first under the same lock. No other window
            // should ever see the Unicode text without the private format.
            if (!EmptyClipboard()) throw new IOException("剪贴板写入失败");
            Publish(localPath, [1]);
            Publish(excludeHistory, [1]);
            if (!IsClipboardFormatAvailable(localPath) || !IsClipboardFormatAvailable(excludeHistory))
                throw new IOException("剪贴板写入失败");
            Publish(13 /* CF_UNICODETEXT */, System.Text.Encoding.Unicode.GetBytes(path + "\0"));
        }
        finally { CloseClipboard(); }
    }

    internal static bool LocalOnly(uint revision)
    {
        var local = localPath != 0 && IsClipboardFormatAvailable(localPath);
        if (localPath == 0 || revision == 0 || revision != Revision)
            throw new IOException("剪贴板内容已更改，请重新粘贴");
        return local;
    }

    internal static uint RequireShared(uint? version = null)
    {
        var revision = version ?? Revision;
        if (LocalOnly(revision)) throw new IOException("本机路径仅可在本机粘贴");
        return revision;
    }

    public static uint Revision
    {
        get
        {
            if (!watching)
            {
                watching = true;
                timer.Tick += async (_, _) => await Collect();
                timer.Start();
            }
            return GetClipboardSequenceNumber();
        }
    }

    private static async Task<JsonElement> Cache(string action, string id = "")
    {
        var request = JsonSerializer.Serialize(new { action, cache_id = id });
        var result = await Backend.Json(["clipboard-files", "--json", "cache", request], CancellationToken.None, TimeSpan.FromSeconds(10), outputLimit: 30 << 20);
        if (result.Exit != 0) throw new IOException("clipboard_cache_operation_failed");
        return result.Data;
    }

    private static bool References(string[] selected, string[] owned)
    {
        var root = Path.GetDirectoryName(owned[0])!;
        return selected.Any(path => Path.GetFullPath(path).Equals(root, StringComparison.OrdinalIgnoreCase)
            || Path.GetFullPath(path).StartsWith(root + Path.DirectorySeparatorChar, StringComparison.OrdinalIgnoreCase)
            || root.StartsWith(Path.GetFullPath(path).TrimEnd(Path.DirectorySeparatorChar) + Path.DirectorySeparatorChar, StringComparison.OrdinalIgnoreCase));
    }

    private static async Task ReleaseLocal(string id)
    {
        try { await Cache("release", id); copies.Remove(id); }
        catch { /* The receipt remains available for the next ownership check. */ }
    }

    private static async Task Collect()
    {
        if (collecting) return;
        collecting = true;
        try
        {
            if (!loaded)
            {
                var result = await Cache("list");
                foreach (var item in result.GetProperty("selections").EnumerateArray())
                    copies.TryAdd(item.Text("cache_id"), item.GetProperty("paths").EnumerateArray().Select(path => path.GetString()!).ToArray());
                loaded = true;
            }
            if (copies.Count == 0) return;
            var revision = Revision;
            var selected = await ReadOnSta(() => FileList(Clipboard.GetDataObject()), CancellationToken.None) ?? [];
            foreach (var copy in copies.ToArray())
            {
                // Releasing a cache awaits the backend. The next selection
                // may now refer to one of the remaining caches.
                if (revision != Revision) return;
                if (pending.Contains(copy.Key) || References(selected, copy.Value) || readers.Any(paths => References(paths, copy.Value))) continue;
                await ReleaseLocal(copy.Key);
            }
        }
        catch { /* An unreadable OS clipboard retains its files. */ }
        finally { collecting = false; }
    }

    private static string ConnectionID(JsonElement request)
    {
        var connection = request.Text("connection_id");
        return string.IsNullOrEmpty(connection) ? "local" : connection;
    }

    private static async Task ReleaseRemote(string connection, string id, CancellationToken token)
    {
        var response = await Backend.Json(["clipboard-files", "--json", "--connection", string.IsNullOrEmpty(connection) ? "local" : connection, "release", id], token, TimeSpan.FromSeconds(10));
        if (response.Exit != 0) throw new IOException("clipboard_selection_release_failed");
    }

    public static async Task<object> Release(JsonElement request, CancellationToken token)
    {
        var id = request.Text("files");
        if (!Guid.TryParse(id, out _)) throw new InvalidDataException("剪贴板文件标识无效");
        await ReleaseRemote(ConnectionID(request), id, token);
        return new { ok = true };
    }

    // A cell range can advertise a bitmap preview without advertising RTF.
    // Even an empty formatted cell should keep its native formats on the host.
    public static string? RichText(IDataObject? data)
    {
        if (data == null) return null;
        var formats = data.GetFormats(autoConvert: false);
        var cells = formats.Any(format =>
            format is "Biff12" or "Biff8" or "Biff5" or "XML Spreadsheet" || format == DataFormats.CommaSeparatedValue);
        if (!cells && !formats.Contains(DataFormats.Rtf)) return null;
        if (data.TryGetData<string>(DataFormats.UnicodeText, autoConvert: true, out var text) && text.Length > 0) return text;
        return cells ? "" : null;
    }

    // Write-side only: text that a guest echo must not replace. Besides RTF and
    // cells this covers CF_HTML (e.g. Figma layers, browser selections), which
    // Read deliberately leaves out of RichText so an image copied with HTML and
    // a URL keeps its image priority.
    public static string? PreservedText(IDataObject? data)
    {
        if (RichText(data) is { } rich) return rich;
        if (data == null || !data.GetFormats(autoConvert: false).Contains(DataFormats.Html)) return null;
        return data.TryGetData<string>(DataFormats.UnicodeText, autoConvert: true, out var text) && text.Length > 0 ? text : null;
    }

    // A guest may echo the host text with Unix line endings. Keep the original
    // clipboard owner and its native formats; genuinely new text still writes.
    public static bool IsHostEcho(IDataObject? data, string incoming) =>
        PreservedText(data) is { } existing && existing.Replace("\r\n", "\n") == incoming.Replace("\r\n", "\n");

    public static async Task<object> Read(JsonElement request, CancellationToken token)
    {
        var revision = Revision;
        if (request.TryGetProperty("revision", out var expected) && expected.GetUInt32() != revision)
            return new { revision, busy = true };
        if (LocalOnly(revision))
        {
            lastImageDigest = null;
            return new { revision, local_only = true };
        }
        var capturedGeneration = generation;
        var selection = await ReadContent(Clipboard.GetDataObject, token, digest: true);
        if (selection == null || capturedGeneration != generation || revision != Revision || LocalOnly(revision))
            return new { revision, busy = true };
        if (selection.Files is { } selected)
        {
            lastImageDigest = null;
            if (request.TryGetProperty("defer_files", out var defer) && defer.ValueKind == JsonValueKind.True)
                return new { revision, files_pending = true, count = selected.Length };
            using var cancellation = CancellationTokenSource.CreateLinkedTokenSource(token, sends.Token);
            readers.Add(selected);
            try
            {
                var connection = ConnectionID(request);
                var arguments = new List<string> { "clipboard-files", "--json", "--connection", connection, "send" };
                arguments.AddRange(selected);
                if (revision != Revision || LocalOnly(revision)) return new { revision, busy = true };
                var response = await Backend.Json(arguments.ToArray(), cancellation.Token, TimeSpan.FromMinutes(30));
                if (response.Exit != 0) throw new IOException(response.Data.Text("message"));
                var files = response.Data.Text("files");
                if (capturedGeneration != generation || revision != Revision)
                {
                    try { await ReleaseRemote(connection, files, CancellationToken.None); } catch { }
                }
                return new { revision, files };
            }
            catch (OperationCanceledException) { throw new IOException("剪贴板文件传递已取消"); }
            finally { readers.Remove(selected); await Collect(); }
        }
        if (selection.Png is { } png)
        {
            var initial = request.TryGetProperty("initial", out var initProp) && initProp.ValueKind == JsonValueKind.True;
            if (!initial && selection.Digest == lastImageDigest) return new { revision, unchanged = true };
            lastImageDigest = selection.Digest;
            return new { revision, png };
        }
        lastImageDigest = null;
        return new { revision, text = selection.Text };
    }

    public static async Task<object> Write(JsonElement request, CancellationToken token)
    {
        _ = Revision;
        var currentGeneration = generation;
        string[]? paths = null;
        var cache = "";
        if (request.Text("files") is { Length: > 0 } id)
        {
            if (!Guid.TryParse(id, out _)) throw new InvalidDataException("剪贴板文件标识无效");
            try
            {
                var response = await Backend.Json(["clipboard-files", "--json", "--connection", ConnectionID(request), "receive", id], token, TimeSpan.FromMinutes(30));
                if (response.Exit != 0) throw new IOException(response.Data.Text("message"));
                paths = response.Data.GetProperty("paths").EnumerateArray().Select(value => value.GetString()!).ToArray();
                cache = response.Data.Text("cache_id");
                if (cache.Length != 0) { copies[cache] = paths; pending.Add(cache); }
            }
            catch { loaded = false; throw; }
        }
        try
        {
            var revision = Revision;
            if (currentGeneration != generation || request.TryGetProperty("revision", out var expected) && expected.GetUInt32() != revision || LocalOnly(revision))
            {
                if (cache.Length != 0) await ReleaseLocal(cache);
                return new { revision = Revision, superseded = true };
            }
            if (paths != null)
            {
                lastImageDigest = null;
                var files = new StringCollection(); files.AddRange(paths);
                WithRetry(() => Clipboard.SetFileDropList(files));
            }
            else if (request.Text("png") is { Length: > 0 } png)
            {
                var bytes = Convert.FromBase64String(png);
                if (bytes.Length > 20 * 1024 * 1024) throw new InvalidDataException("图片不能超过 20 MB");
                using var input = new MemoryStream(bytes);
                using var image = Image.FromStream(input);
                if ((long)image.Width * image.Height > 40_000_000) throw new InvalidDataException("图片不能超过 4000 万像素");
                var digest = ComputeImageDigest(image);
                var sameOnClipboard = false;
                if (WithRetry(Clipboard.ContainsImage))
                {
                    try
                    {
                        using var existing = WithRetry(Clipboard.GetImage);
                        if (existing != null && (long)existing.Width * existing.Height <= 40_000_000)
                        {
                            sameOnClipboard = ComputeImageDigest(existing) == digest;
                        }
                    }
                    catch { /* Fall through to write if existing image cannot be inspected. */ }
                }
                lastImageDigest = digest;
                if (!sameOnClipboard)
                {
                    // Publish both DIB/Bitmap and PNG stream so transparency survives in modern Windows apps.
                    using var pngCopy = new MemoryStream(bytes, writable: false);
                    var data = new DataObject();
                    data.SetImage(image);
                    data.SetData("PNG", false, pngCopy);
                    WithRetry(() => Clipboard.SetDataObject(data, copy: true));
                }
            }
            else if (request.TryGetProperty("text", out var text))
            {
                lastImageDigest = null;
                var value = text.GetString() ?? "";
                if (System.Text.Encoding.UTF8.GetByteCount(value) > 2 * 1024 * 1024) throw new InvalidDataException("文本不能超过 2 MB");
                if (!IsHostEcho(WithRetry(Clipboard.GetDataObject), value))
                {
                    WithRetry(() => { if (value.Length == 0) Clipboard.Clear(); else Clipboard.SetText(value); });
                }
            }
            else throw new InvalidDataException("剪贴板格式无效");
            var writtenRevision = Revision;
            if (cache.Length != 0) { try { await Cache("publish", cache); } catch { } }
            return new { revision = writtenRevision };
        }
        finally { pending.Remove(cache); await Collect(); }
    }
}
