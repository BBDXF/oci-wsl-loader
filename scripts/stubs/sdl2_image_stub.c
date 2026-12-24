/* Stand-in for libSDL2_image-2.0.so.0.
 *
 * QEMU's ui-sdl.so links SDL2_image only to load its window icon (IMG_Load). The real library drags in the PNG/TIFF/JPEG/WebP/
 * AVIF/JXL decoders (about 8 MB) for a 64x64 icon, so the loader ships this stub instead: IMG_Load fails, QEMU then simply opens
 * the window without an icon.
 */
void *IMG_Load(const char *file) { (void)file; return 0; }
