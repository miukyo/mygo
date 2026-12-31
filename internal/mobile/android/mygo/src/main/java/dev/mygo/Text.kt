package dev.mygo

import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Paint
import android.graphics.Path
import android.graphics.PorterDuff
import android.graphics.Rect
import android.graphics.RectF
import android.graphics.Typeface
import android.graphics.fonts.FontStyle
import android.graphics.fonts.SystemFonts
import android.os.Build
import java.io.File
import java.nio.ByteBuffer
import kotlin.math.abs
import kotlin.math.ceil
import kotlin.math.floor

/**
 * Text of native UI, measured and drawn as a TextView measures and draws
 * it: Minikin lays it out, Skia draws it. Go breaks lines itself and asks
 * how wide words are (getTextRunAdvances) and what a cluster looks like
 * (drawText). A piece of a word whose letters join, where its style
 * changes, is measured and drawn within the word in its run's direction,
 * as TextLine measures and draws a span (getRunAdvance, drawTextRun).
 */
object Text {
    // The faces the app registered under each family, a weight and style each.
    private val registered = HashMap<String, ArrayList<Typeface>>()
    private val faces = HashMap<String, Typeface>()
    private val paint = Paint(Paint.ANTI_ALIAS_FLAG or Paint.SUBPIXEL_TEXT_FLAG)
    private val bounds = Rect()
    private val inkPath = Path()
    private val ink = RectF()
    private var bitmap: Bitmap? = null
    private var canvas: Canvas? = null
    private var pixelBuf: ByteBuffer? = null
    private var advScratch = FloatArray(0)
    private var lastTypeface: Typeface? = null
    private var lastSize = -1f
    private var lastFeatures: String? = null
    private var lastColor = 0

    // The largest width and height the reused bitmap grows to: a larger
    // run draws into a bitmap of its own, let go of at once, so that one
    // large glyph does not keep megabytes for the app's life.
    private const val MAX_SCRATCH = 256

    /** Releases the reusable scratch bitmap and pixel buffer while keeping
     * resolved Typeface references warm across backgrounding. */
    @Synchronized
    fun trimScratch() {
        bitmap?.recycle()
        bitmap = null
        canvas = null
        pixelBuf = null
        advScratch = FloatArray(0)
    }

    /** Lets go of the scratch bitmap and the typefaces looked up, which
     * the next text makes again, as the system runs short of memory. */
    @Synchronized
    fun trim() {
        trimScratch()
        faces.clear()
        lastTypeface = null
        lastSize = -1f
        lastFeatures = null
        lastColor = 0
    }

    private val systemMono: Typeface by lazy {
        if (isMonospaced(Typeface.MONOSPACE)) return@lazy Typeface.MONOSPACE
        if (Build.VERSION.SDK_INT >= 29) {
            val candidates = try {
                SystemFonts.getAvailableFonts()
                    .filter { f ->
                        val name = f.file?.name?.lowercase() ?: return@filter false
                        name.contains("mono") && f.style.slant == FontStyle.FONT_SLANT_UPRIGHT
                    }
                    .sortedBy { abs(it.style.weight - FontStyle.FONT_WEIGHT_NORMAL) }
            } catch (_: Throwable) {
                emptyList()
            }
            for (font in candidates) {
                val file = font.file ?: continue
                try {
                    val tf = Typeface.createFromFile(file)
                    if (isMonospaced(tf)) return@lazy tf
                } catch (_: Throwable) {
                }
            }
        }
        for (path in arrayOf(
            "/system/fonts/DroidSansMono.ttf",
            "/system/fonts/RobotoMono-Regular.ttf",
            "/system/fonts/CutiveMono.ttf",
        )) {
            val file = File(path)
            if (file.isFile) {
                try {
                    val tf = Typeface.createFromFile(file)
                    if (isMonospaced(tf)) return@lazy tf
                } catch (_: Throwable) {
                }
            }
        }
        Typeface.MONOSPACE
    }

    private fun isMonospaced(tf: Typeface): Boolean {
        val p = Paint().apply {
            typeface = tf
            textSize = 100f
        }
        val wi = p.measureText("i")
        val ww = p.measureText("W")
        return wi > 0f && abs(ww - wi) < 0.5f
    }

    /** The typeface of a CSS-like list of families, at a weight. */
    private fun typeface(families: String, weight: Long, italic: Boolean): Typeface {
        val key = "$families|$weight|$italic"
        faces[key]?.let { return it }
        var base: Typeface? = null
        for (raw in families.split(',')) {
            val f = raw.trim().trim('"', '\'')
            base = registered[f]?.let { nearest(it, weight, italic) } ?: when (f.lowercase()) {
                "", "system-ui", "sans-serif", "ui-sans-serif", "-apple-system" -> Typeface.SANS_SERIF
                "serif", "ui-serif" -> Typeface.SERIF
                "monospace", "ui-monospace" -> systemMono
                else -> Typeface.create(f, Typeface.NORMAL).takeIf { it != Typeface.DEFAULT }
            }
            if (base != null) break
        }
        val face = if (Build.VERSION.SDK_INT >= 28) {
            Typeface.create(base ?: Typeface.SANS_SERIF, weight.toInt().coerceIn(1, 1000), italic)
        } else {
            Typeface.create(base ?: Typeface.SANS_SERIF, (if (weight >= 600) Typeface.BOLD else 0) or (if (italic) Typeface.ITALIC else 0))
        }
        if (faces.size > 256) faces.clear()
        faces[key] = face
        return face
    }

    /**
     * The face of a family nearest a weight and style: Android makes it
     * heavier or slants it as the text asks, which a lighter face drawn
     * bold or a bold one drawn regular would get wrong.
     */
    private fun nearest(faces: List<Typeface>, weight: Long, italic: Boolean): Typeface =
        faces.minBy { (if (it.isItalic == italic) 0 else 10_000) + abs(weightOf(it) - weight.toInt()) }

    private fun weightOf(t: Typeface): Int =
        if (Build.VERSION.SDK_INT >= 28) t.weight else if (t.isBold) 700 else 400

    private fun set(family: String, size: Double, weight: Long, italic: Boolean, noKern: Boolean = false, run: Boolean = false): Paint {
        val tf = typeface(family, weight, italic)
        if (tf !== lastTypeface) {
            paint.typeface = tf
            lastTypeface = tf
        }
        val sz = size.toFloat()
        if (sz != lastSize) {
            paint.textSize = sz
            lastSize = sz
        }
        // Go draws clusters alone, which ligatures would join: "fl" would
        // take the advance of both, and draw as an f before a gap. A run,
        // a word whose letters join laid out within the word, keeps them,
        // as a TextView's span does: fonts set Arabic with them, as
        // Scheherazade New puts an ayah's number inside its mark (U+06DD).
        val f = when {
            run && noKern -> "'kern' 0"
            run -> ""
            noKern -> "'liga' 0, 'clig' 0, 'kern' 0"
            else -> "'liga' 0, 'clig' 0"
        }
        if (f != lastFeatures) {
            paint.fontFeatureSettings = f
            lastFeatures = f
        }
        if (lastColor != Color.WHITE) {
            paint.color = Color.WHITE
            lastColor = Color.WHITE
        }
        return paint
    }

    @Synchronized
    fun metrics(c: TextMetricsCall): TextMetricsReply {
        val p = set(c.family, c.size, c.weight, c.italic)
        val m = p.fontMetrics
        val r = TextMetricsReply()
        r.ascent = -m.ascent.toDouble()
        r.descent = m.descent.toDouble()
        r.xHeight = inkTop(p, "x")
        r.capHeight = inkTop(p, "H")
        if (Build.VERSION.SDK_INT >= 29) {
            r.underlinePosition = p.underlinePosition.toDouble()
            r.underlineThickness = p.underlineThickness.toDouble()
            r.strikePosition = -p.strikeThruPosition.toDouble()
        } else {
            r.underlinePosition = c.size / 10
            r.underlineThickness = maxOf(c.size / 14, 1.0)
            r.strikePosition = r.xHeight / 2
        }
        return r
    }

    // How high a glyph's outline reaches above the baseline, unrounded,
    // as getTextBounds's whole pixels are not.
    private fun inkTop(p: Paint, s: String): Double {
        inkPath.reset()
        p.getTextPath(s, 0, s.length, 0f, 0f, inkPath)
        inkPath.computeBounds(ink, true)
        return -ink.top.toDouble()
    }

    @Synchronized
    fun measure(c: MeasureTextCall): MeasureTextReply {
        val p = set(c.family, c.size, c.weight, c.italic, c.noKern)
        val r = MeasureTextReply()
        r.widths = DoubleArray(c.texts.size) { i ->
            val t = c.texts[i]
            p.getRunAdvance(t, 0, t.length, 0, t.length, false, t.length).toDouble()
        }
        return r
    }

    @Synchronized
    fun measureRun(c: MeasureTextRunCall): MeasureTextRunReply {
        val p = set(c.family, c.size, c.weight, c.italic, c.noKern, run = true)
        val t = c.text
        val start = c.start.toInt().coerceIn(0, t.length)
        val end = c.end.toInt().coerceIn(start, t.length)
        val r = MeasureTextRunReply()
        r.width = p.getRunAdvance(t, start, end, 0, t.length, c.rtl, end).toDouble()
        return r
    }

    @Synchronized
    fun advances(c: TextAdvancesCall): TextAdvancesReply {
        val p = set(c.family, c.size, c.weight, c.italic, c.noKern)
        val n = measureAdvances(p, c.text, c.rtl)
        val r = TextAdvancesReply()
        r.advances = DoubleArray(n) { advScratch[it].toDouble() }
        return r
    }

    private fun measureAdvances(p: Paint, text: String, rtl: Boolean): Int {
        val n = text.length
        if (n == 0) return 0
        if (advScratch.size < n) {
            advScratch = FloatArray(maxOf(n, advScratch.size * 2, 64))
        }
        val chars = text.toCharArray()
        val out = advScratch
        if (Build.VERSION.SDK_INT >= 29) {
            p.getTextRunAdvances(chars, 0, n, 0, n, rtl, out, 0)
        } else {
            // Before Android 10 only the pen at each offset of the run is
            // public: the advances are their differences, which sum to the
            // same pens at the clusters' bounds.
            var pen = 0f
            for (i in 0 until n) {
                val next = p.getRunAdvance(chars, 0, n, 0, n, rtl, i + 1)
                out[i] = next - pen
                pen = next
            }
        }
        return n
    }

    @Synchronized
    fun advancesBatch(c: TextAdvancesBatchCall): TextAdvancesBatchReply {
        val p = set(c.family, c.size, c.weight, c.italic, c.noKern)
        val counts = WireWriter()
        var total = 0
        for (text in c.texts) total += text.length
        val flat = DoubleArray(total)
        var pos = 0
        for (text in c.texts) {
            val n = measureAdvances(p, text, c.rtl)
            counts.uvarint(n.toLong())
            for (i in 0 until n) flat[pos++] = advScratch[i].toDouble()
        }
        return TextAdvancesBatchReply(advances = flat, counts = counts.toByteArray())
    }

    private fun isBlankRange(s: String, start: Int, end: Int): Boolean {
        for (i in start until end) {
            if (!s[i].isWhitespace()) return false
        }
        return true
    }

    @Synchronized
    fun draw(c: DrawTextCall): DrawTextReply {
        val run = c.end > 0
        val p = set(c.family, c.size, c.weight, c.italic, run = run)
        return drawGlyph(p, c.text, c.scale, c.dx, c.start.toInt(), c.end.toInt(), run, c.rtl)
    }

    @Synchronized
    fun drawBatch(c: DrawTextBatchCall): DrawTextBatchReply {
        val reader = WireReader(c.items)
        val count = reader.uvarint().toInt().coerceAtLeast(0)
        val out = WireWriter()
        out.uvarint(count.toLong())
        var p: Paint? = null
        var lastRun = false
        for (i in 0 until count) {
            val t = reader.string()
            val dx = reader.float()
            val start = reader.int().toInt()
            val end = reader.int().toInt()
            val rtl = reader.bool()
            val run = end > 0
            if (p == null || run != lastRun) {
                p = set(c.family, c.size, c.weight, c.italic, run = run)
                lastRun = run
            }
            val g = drawGlyph(p, t, c.scale, dx, start, end, run, rtl)
            out.int(g.left)
            out.int(g.top)
            out.int(g.width)
            out.int(g.height)
            out.bool(g.color)
            out.bytes(g.pixels)
        }
        return DrawTextBatchReply(glyphs = out.toByteArray())
    }

    private fun drawGlyph(p: Paint, t: String, s: Double, dx: Double, rawStart: Int, rawEnd: Int, run: Boolean, rtl: Boolean): DrawTextReply {
        val r = DrawTextReply()
        // A run: units [start, end) of the text, laid out within the whole.
        val start = if (run) rawStart.coerceIn(0, t.length) else 0
        val end = if (run) rawEnd.coerceIn(start, t.length) else t.length
        if (isBlankRange(t, start, end)) return r
        // The font at the size text was measured at, the canvas scaled, as
        // the measurements were made.
        p.getTextBounds(t, 0, t.length, bounds)
        if (run) {
            // The run draws from the pen at its left, where the whole
            // draws from its own: the whole's ink, moved there, and the
            // run's advance, hold the run's ink.
            val n = t.length
            val whole = p.getRunAdvance(t, 0, n, 0, n, rtl, n)
            val at = if (rtl) whole - p.getRunAdvance(t, 0, n, 0, n, true, end) else p.getRunAdvance(t, 0, n, 0, n, false, start)
            val adv = p.getRunAdvance(t, start, end, 0, n, rtl, end)
            bounds.left = minOf(floor(bounds.left - at).toInt(), 0)
            bounds.right = maxOf(ceil(bounds.right - at).toInt(), ceil(adv).toInt())
        }
        val pad = 2
        var left = floor(bounds.left * s + dx).toInt() - pad
        val right = ceil(bounds.right * s + dx).toInt() + pad
        val top = floor(bounds.top * s).toInt() - pad
        val bottom = ceil(bounds.bottom * s).toInt() + pad
        var w = right - left
        val h = bottom - top
        if (w <= 2 * pad || h <= 2 * pad || w > 2048 || h > 2048) return r
        val reuse = w <= MAX_SCRATCH && h <= MAX_SCRATCH
        val bm: Bitmap
        val cv: Canvas
        val buf: ByteBuffer
        if (reuse) {
            var b = bitmap
            if (b == null || b.width < w || b.height < h) {
                val prevW = b?.width ?: 0
                val prevH = b?.height ?: 0
                b?.recycle()
                b = Bitmap.createBitmap(maxOf(w, prevW, 64), maxOf(h, prevH, 64), Bitmap.Config.ARGB_8888)
                bitmap = b
                canvas = Canvas(b)
                if (pixelBuf == null || pixelBuf!!.capacity() < b.byteCount) {
                    pixelBuf = ByteBuffer.allocate(b.byteCount)
                }
            }
            bm = b!!
            cv = canvas!!
            buf = pixelBuf!!
        } else {
            bm = Bitmap.createBitmap(w, h, Bitmap.Config.ARGB_8888)
            cv = Canvas(bm)
            buf = ByteBuffer.allocate(bm.byteCount)
        }
        try {
            cv.save()
            cv.clipRect(0, 0, w, h)
            cv.drawColor(Color.TRANSPARENT, PorterDuff.Mode.CLEAR)
            cv.translate((dx - left).toFloat(), (-top).toFloat())
            cv.scale(s.toFloat(), s.toFloat())
            if (run) cv.drawTextRun(t, start, end, 0, t.length, 0f, 0f, rtl, p) else cv.drawText(t, 0f, 0f, p)
            cv.restore()
            buf.clear()
            bm.copyPixelsToBuffer(buf)
            val px = buf.array()
            val stride = bm.width * 4
            // A run's box holds its whole word's room: only the columns it
            // inked are kept, with the pad around them.
            var x0 = 0
            if (run) {
                var lo = w
                var hi = -1
                for (y in 0 until h) for (x in 0 until w) {
                    if (px[y * stride + x * 4 + 3].toInt() != 0) {
                        if (x < lo) lo = x
                        if (x > hi) hi = x
                    }
                }
                if (hi < 0) return r
                x0 = maxOf(lo - pad, 0)
                w = minOf(hi + pad + 1, w) - x0
                left += x0
            }
            // White text is as covered as it is opaque; other colors are an
            // emoji's.
            var color = false
            loop@ for (y in 0 until h) for (x in 0 until w) {
                val i = y * stride + (x0 + x) * 4
                val a = px[i + 3].toInt() and 0xff
                if (a > 32) {
                    val lim = a - 24
                    if ((px[i].toInt() and 0xff) < lim || (px[i + 1].toInt() and 0xff) < lim || (px[i + 2].toInt() and 0xff) < lim) {
                        color = true
                        break@loop
                    }
                }
            }
            r.left = left.toLong()
            r.top = top.toLong()
            r.width = w.toLong()
            r.height = h.toLong()
            r.color = color
            r.pixels = if (color) {
                ByteArray(w * h * 4).also { out -> for (y in 0 until h) System.arraycopy(px, y * stride + x0 * 4, out, y * w * 4, w * 4) }
            } else {
                val out = ByteArray(w * h)
                var dst = 0
                for (y in 0 until h) {
                    var src = y * stride + x0 * 4 + 3
                    for (x in 0 until w) {
                        out[dst++] = px[src]
                        src += 4
                    }
                }
                out
            }
            return r
        } finally {
            if (!reuse) bm.recycle()
        }
    }

    @Synchronized
    fun register(c: RegisterFontCall): RegisterFontReply {
        val r = RegisterFontReply()
        try {
            val f = File.createTempFile("font", ".ttf", HostImpl.app.cacheDir)
            f.writeBytes(c.data)
            val face = Typeface.createFromFile(f)
            f.delete()
            val family = c.family.ifEmpty { "font${registered.size + 1}" }
            registered.getOrPut(family) { ArrayList() }.add(face)
            faces.clear()
            lastTypeface = null
            r.family = family
        } catch (e: Exception) {
            r.error = "mygo: ${e.message}"
        }
        return r
    }
}
