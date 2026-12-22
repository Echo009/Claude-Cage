using System.Drawing.Drawing2D;
using System.Drawing.Imaging;
using System.Runtime.InteropServices;

namespace Cage.Windows;

// Renders the PNG normalized by the desktop profile at the exact sizes the
// taskbar and the notification area use. Each Icon owns a copied handle, so
// the caller disposes an icon once it is replaced.
internal static class AppIcon
{
    internal const int MaxEncodedLength = 4 * 1024 * 1024;
    private const string ApplyFailed = "应用图标未能应用，请重新打开 Cage";

    internal static (Icon Window, Icon Tray) FromPng(string encoded, int windowSize, int traySize)
    {
        byte[] data;
        try { data = encoded.Length is > 0 and <= MaxEncodedLength ? Convert.FromBase64String(encoded) : throw new FormatException(); }
        catch (FormatException) { throw new InvalidDataException(ApplyFailed); }
        using var stream = new MemoryStream(data);
        Bitmap source;
        try { source = new Bitmap(stream); }
        catch (ArgumentException) { throw new InvalidDataException(ApplyFailed); }
        using (source)
        {
            if (source.Width != source.Height || source.Width is < 16 or > 1024) throw new InvalidDataException(ApplyFailed);
            var window = Render(source, windowSize);
            try { return (window, Render(source, traySize)); }
            catch { window.Dispose(); throw; }
        }
    }

    private static Icon Render(Image source, int size)
    {
        using var bitmap = new Bitmap(size, size, PixelFormat.Format32bppArgb);
        using (var graphics = Graphics.FromImage(bitmap))
        using (var attributes = new ImageAttributes())
        {
            graphics.InterpolationMode = InterpolationMode.HighQualityBicubic;
            graphics.PixelOffsetMode = PixelOffsetMode.HighQuality;
            graphics.CompositingMode = CompositingMode.SourceCopy;
            attributes.SetWrapMode(WrapMode.TileFlipXY);
            graphics.DrawImage(source, new Rectangle(0, 0, size, size), 0, 0, source.Width, source.Height, GraphicsUnit.Pixel, attributes);
        }
        var handle = bitmap.GetHicon();
        try
        {
            using var borrowed = Icon.FromHandle(handle);
            return (Icon)borrowed.Clone();
        }
        finally { DestroyIcon(handle); }
    }

    [DllImport("user32.dll")]
    private static extern bool DestroyIcon(IntPtr handle);
}
