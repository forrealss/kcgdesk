#version 300 es
// Memperbesar gambar kamera HP dan mempertajamnya. Pembesarannya Catmull-Rom;
// penajamnya menaikkan selisih dengan rata-rata sekitarnya, lebih lemah di bagian
// yang polos (supaya bintik kompresi tidak ikut tajam) dan dibatasi warna
// sekitarnya (supaya tidak muncul garis tepi palsu).
precision highp float;
in vec2 v_texcoord;
out vec4 color;
uniform sampler2D tex;
uniform float width;
uniform float height;

vec3 at(ivec2 p) { return texelFetch(tex, clamp(p, ivec2(0), textureSize(tex, 0) - 1), 0).rgb; }

vec4 weights(float t) {
  float t2 = t * t, t3 = t2 * t;
  return 0.5 * vec4(-t3 + 2.0 * t2 - t, 3.0 * t3 - 5.0 * t2 + 2.0, -3.0 * t3 + 4.0 * t2 + t, t3 - t2);
}

void main() {
  vec2 src = vec2(textureSize(tex, 0)), dst = vec2(width, height);
  float scale = min(dst.x / src.x, dst.y / src.y); // rasio dijaga; sisanya hitam
  vec2 p = (v_texcoord * dst - 0.5 * (dst - src * scale)) / scale;
  if (p.x < 0.0 || p.y < 0.0 || p.x >= src.x || p.y >= src.y) {
    color = vec4(0.0, 0.0, 0.0, 1.0);
    return;
  }
  p -= 0.5;
  ivec2 base = ivec2(floor(p));
  vec2 f = fract(p);
  vec4 wx = weights(f.x), wy = weights(f.y);
  vec3 c = vec3(0.0), mean = vec3(0.0), lo = vec3(1.0), hi = vec3(0.0);
  for (int y = 0; y < 4; y++) {
    for (int x = 0; x < 4; x++) {
      vec3 t = at(base + ivec2(x - 1, y - 1));
      c += t * wx[x] * wy[y];
      mean += t * 0.0625;
      if (x > 0 && x < 3 && y > 0 && y < 3) {
        lo = min(lo, t);
        hi = max(hi, t);
      }
    }
  }
  vec3 range = hi - lo;
  float amount = scale > 1.05 ? 0.5 * smoothstep(0.02, 0.08, max(range.r, max(range.g, range.b))) : 0.0;
  c = clamp(c + amount * (c - mean), lo - 0.12 * range, hi + 0.12 * range);
  color = vec4(clamp(c, 0.0, 1.0), 1.0);
}
