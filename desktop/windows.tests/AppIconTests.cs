using System.Drawing;
using System.Drawing.Imaging;
using Cage.Windows;

internal static class AppIconTests
{
    internal static void Run()
    {
        var assertions = 0;
        void Check(bool value, string message)
        {
            assertions++;
            if (!value) throw new InvalidOperationException(message);
        }
        void Reject(string encoded, string message)
        {
            assertions++;
            try { using var _ = AppIcon.FromPng(encoded, 32, 16).Window; }
            catch (InvalidDataException) { return; }
            throw new InvalidOperationException(message);
        }
        string Png(int width, int height)
        {
            using var bitmap = new Bitmap(width, height, PixelFormat.Format32bppArgb);
            using (var graphics = Graphics.FromImage(bitmap)) graphics.Clear(Color.FromArgb(255, 200, 30, 30));
            using var stream = new MemoryStream();
            bitmap.Save(stream, ImageFormat.Png);
            return Convert.ToBase64String(stream.ToArray());
        }

        var (window, tray) = AppIcon.FromPng(Png(512, 512), 32, 16);
        using (window)
        using (tray)
        {
            Check(window.Width == 32 && window.Height == 32, "window icon was not rendered at the taskbar size");
            Check(tray.Width == 16 && tray.Height == 16, "tray icon was not rendered at the notification area size");
            using var pixels = tray.ToBitmap();
            var center = pixels.GetPixel(8, 8);
            Check(center.A == 255 && center.R > 150 && center.G < 80, "tray icon lost the image content");
        }
        // The previous icon stays in use when a payload cannot be applied.
        Reject("", "empty icon accepted");
        Reject("%%%", "invalid Base64 accepted");
        Reject(Convert.ToBase64String("not an image"u8.ToArray()), "non-image data accepted");
        Reject(Png(64, 32), "non-square icon accepted");
        Reject(Png(8, 8), "icon below the minimum size accepted");
        Reject(new string('A', AppIcon.MaxEncodedLength + 4), "oversized payload accepted");
        Console.WriteLine($"Windows app icon: {assertions} assertions passed; sizes, content and rejected payloads verified.");
    }
}
