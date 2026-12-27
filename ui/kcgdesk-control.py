#!/usr/bin/python3
"""kcgdesk: panel kontrol di laptop.

Hidupkan/matikan kcgdesk, atur agar menyala otomatis saat login, lihat alamat
dan QR untuk HP, serta ganti password. kcgdesk sendiri berjalan sebagai service
systemd user (kcgdesk.service); aplikasi ini hanya mengendalikannya, jadi
menutup jendela tidak mematikan kcgdesk.
"""

import glob
import json
import os
import shutil
import subprocess

import gi

gi.require_version("Gtk", "4.0")
gi.require_version("Adw", "1")
from gi.repository import Adw, Gdk, Gio, GLib, Gtk  # noqa: E402

APP_ID = "local.kcgdesk.Control"
SERVICE = "kcgdesk.service"
HERE = os.path.dirname(os.path.realpath(__file__))


def find_agent():
    """Binary agent: di folder proyek (dipasang dari source) atau /usr/bin (paket .deb)."""
    in_project = os.path.join(os.path.dirname(HERE), "kcgdesk")
    if os.path.isfile(in_project) and os.access(in_project, os.X_OK):
        return in_project
    return shutil.which("kcgdesk") or "/usr/bin/kcgdesk"


DESK = find_agent()
RUNTIME = os.path.join(os.environ.get("XDG_RUNTIME_DIR", "/tmp"), "kcgdesk")
ENV_FILE = os.path.join(GLib.get_user_config_dir(), "kcgdesk", "env")
# Izin berbagi layar yang disimpan GNOME (restore token). Dihapus = saat
# menyala lagi, kcgdesk memunculkan dialog izin GNOME.
TOKEN_FILE = os.path.join(GLib.get_user_config_dir(), "kcgdesk", "restore_token")
CLIP_TEXT = {
    "on": "Aktif · teks yang disalin bisa dibawa antara HP dan laptop",
    "off": "Belum diizinkan · perlu izin GNOME sekali lagi, di depan laptop",
    "unsupported": "Belum didukung Ubuntu di laptop ini",
}
# Kamera virtual tempat kamera HP masuk (linux/siapkan-kamera.sh, camera.go).
CAMERA_LABEL = "Kamera HP (kcgdesk)"
SCREEN_TEXT = {
    "on": "Bisa dibuat gelap seperti sleep, tapi tetap dipakai dari HP. Begitu disentuh, laptop terkunci.",
    "off": "Sedang mati · begitu disentuh, laptop terkunci dan layarnya menyala",
    "": "Tidak bisa dimatikan lewat kcgdesk di laptop ini",
    None: "Tersedia setelah kcgdesk dinyalakan ulang",  # yang jalan masih versi lama
}

CSS = """
.qr-frame { background: white; border-radius: 12px; padding: 12px; }
.footnote { opacity: 0.7; }
.camera { background: black; color: white; }
.camera headerbar { background: rgba(0, 0, 0, 0.55); color: white; }
"""


def systemctl(*args):
    """systemctl --user yang cepat (cek status). Kosong kalau gagal."""
    try:
        r = subprocess.run(["systemctl", "--user", *args, SERVICE],
                           capture_output=True, text=True, timeout=3)
        return r.stdout.strip()
    except (OSError, subprocess.TimeoutExpired):
        return ""


def read_status():
    """Status yang ditulis agent kcgdesk (alamat, jumlah perangkat, mode password)."""
    try:
        with open(os.path.join(RUNTIME, "status.json"), encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


def camera_device():
    """Perangkat kamera virtual kcgdesk; None = belum disiapkan."""
    for f in glob.glob("/sys/class/video4linux/*/name"):
        try:
            with open(f, encoding="utf-8") as h:
                if h.read().strip() == CAMERA_LABEL:
                    return "/dev/" + os.path.basename(os.path.dirname(f))
        except OSError:
            pass
    return None


def camera_source():
    """Gambar untuk jendela Kamera HP; None = kamera HP belum menyala.

    Bukan dari kamera virtualnya: itu hanya bisa dibaca satu aplikasi dalam satu
    waktu, jadi jendela yang terbuka akan menghalangi Zoom (lihat camera_linux.go).
    """
    socks = glob.glob(os.path.join(RUNTIME, "kamera-*.sock"))
    try:
        return "unixfdsrc socket-path=" + max(socks, key=os.path.getmtime)
    except (ValueError, OSError):
        return None


def camera_supported():
    """Kernel Ubuntu ini punya modul kamera virtual."""
    try:
        return subprocess.run(["modinfo", "-n", "v4l2loopback"], capture_output=True, timeout=3).returncode == 0
    except (OSError, subprocess.TimeoutExpired):
        return False


def camera_setup_script():
    in_project = os.path.join(os.path.dirname(HERE), "linux", "siapkan-kamera.sh")
    return in_project if os.path.isfile(in_project) else "/usr/lib/kcgdesk/siapkan-kamera.sh"


def password_configured():
    try:
        with open(ENV_FILE, encoding="utf-8") as f:
            return any(line.startswith("DESK_PASSWORD_HASH=") for line in f)
    except OSError:
        return False


class CameraWindow(Adw.Window):
    """Jendela yang isinya hanya gambar kamera HP, untuk dipilih di Share Screen.

    Judulnya disembunyikan selama mouse tidak di atas jendela, supaya tidak ikut
    terlihat; jendelanya bisa digeser dengan menarik gambarnya.
    """

    def __init__(self, parent):
        super().__init__(title="Kamera HP", default_width=960, default_height=540, application=parent.get_application())
        self.pipe = None
        self.picture = Gtk.Picture(content_fit=Gtk.ContentFit.CONTAIN, can_shrink=True, alternative_text="Kamera HP")
        self.hint = Gtk.Label(wrap=True, justify=Gtk.Justification.CENTER, margin_start=24, margin_end=24,
                              label="Menunggu kamera HP.\nDi HP: buka Menu, lalu ketuk Kamera HP.")
        self.stack = Gtk.Stack()
        self.stack.add_child(self.hint)
        self.stack.add_child(self.picture)
        handle = Gtk.WindowHandle(child=self.stack)
        self.view = Adw.ToolbarView(content=handle, extend_content_to_top_edge=True)
        self.view.add_css_class("camera")
        self.view.add_top_bar(Adw.HeaderBar())
        self.set_content(self.view)
        motion = Gtk.EventControllerMotion()
        motion.connect("motion", lambda *_: self.show_bar())
        motion.connect("leave", lambda *_: self.view.set_reveal_top_bars(self.pipe is None))
        self.view.add_controller(motion)
        self.hide_id = 0
        self.connect("close-request", self.on_close)
        self.retry()
        self.timer = GLib.timeout_add_seconds(1, self.retry)

    def show_bar(self):
        self.view.set_reveal_top_bars(True)
        if self.hide_id:
            GLib.source_remove(self.hide_id)

        def hide():
            self.hide_id = 0
            self.view.set_reveal_top_bars(self.pipe is None)
            return GLib.SOURCE_REMOVE

        self.hide_id = GLib.timeout_add_seconds(2, hide)

    def retry(self):
        source = None if self.pipe else camera_source()
        if not source:
            return GLib.SOURCE_CONTINUE
        gi.require_version("Gst", "1.0")
        from gi.repository import Gst
        Gst.init(None)
        try:
            self.pipe = Gst.parse_launch(source + " ! queue ! videoconvert ! gtk4paintablesink name=sink sync=false")
        except GLib.Error:
            self.hint.set_label("Pasang dulu paket gstreamer1.0-gtk4, lalu buka lagi jendela ini.")
            return GLib.SOURCE_CONTINUE
        sink = self.pipe.get_by_name("sink")
        bus = self.pipe.get_bus()
        bus.add_signal_watch()
        bus.connect("message::error", lambda *_: self.stop())
        bus.connect("message::eos", lambda *_: self.stop())
        bus.connect("message::async-done", lambda *_: self.started())
        self.picture.set_paintable(sink.props.paintable)
        self.pipe.set_state(Gst.State.PLAYING)
        return GLib.SOURCE_CONTINUE

    def started(self):
        if self.pipe:
            self.stack.set_visible_child(self.picture)
            self.show_bar()

    def stop(self):
        if self.pipe:
            from gi.repository import Gst
            self.pipe.get_bus().remove_signal_watch()
            self.pipe.set_state(Gst.State.NULL)
            self.pipe = None
        self.stack.set_visible_child(self.hint)
        self.view.set_reveal_top_bars(True)

    def on_close(self, _win):
        GLib.source_remove(self.timer)
        if self.hide_id:
            GLib.source_remove(self.hide_id)
            self.hide_id = 0
        self.stop()
        return False


class Window(Adw.ApplicationWindow):
    def __init__(self, app):
        super().__init__(application=app, title="kcgdesk", default_width=440, default_height=1010)
        self.busy = False     # sedang menyalakan/mematikan
        self.syncing = False  # sedang menyamakan saklar dengan status asli (bukan klik user)
        self.qr_key = None    # mtime qr.svg yang sedang tampil

        self.toasts = Adw.ToastOverlay()
        view = Adw.ToolbarView()
        view.add_top_bar(Adw.HeaderBar())
        page = Adw.PreferencesPage()

        # kcgdesk: hidup/mati dan otomatis saat login
        group = Adw.PreferencesGroup()
        self.active_row = Adw.SwitchRow(title="kcgdesk aktif", subtitle="…")
        self.auto_row = Adw.SwitchRow(title="Nyalakan otomatis",
                                      subtitle="Menyala sendiri setiap kali kamu login ke Ubuntu")
        self.screen_row = Adw.ActionRow(title="Layar laptop", subtitle="…")
        self.screen_btn = Gtk.Button(label="Matikan", valign=Gtk.Align.CENTER, visible=False)
        self.screen_btn.connect("clicked", self.on_screen)
        self.screen_row.add_suffix(self.screen_btn)
        group.add(self.active_row)
        group.add(self.auto_row)
        group.add(self.screen_row)
        self.camera_row = Adw.ActionRow(title="Kamera HP", subtitle="…")
        self.camera_btn = Gtk.Button(label="Siapkan…", valign=Gtk.Align.CENTER, visible=False)
        self.camera_btn.connect("clicked", self.on_camera)
        self.camera_row.add_suffix(self.camera_btn)
        self.camera_ok = camera_supported()
        self.camera_win = None
        group.add(self.camera_row)
        page.add(group)

        # akses dari HP: alamat + QR
        self.access_group = Adw.PreferencesGroup(title="Akses dari HP")
        self.url_row = Adw.ActionRow(title="Alamat", subtitle="…", subtitle_selectable=True)
        self.copy_btn = Gtk.Button(icon_name="edit-copy-symbolic", valign=Gtk.Align.CENTER,
                                   tooltip_text="Salin alamat")
        self.copy_btn.add_css_class("flat")
        self.copy_btn.connect("clicked", self.on_copy)
        self.url_row.add_suffix(self.copy_btn)
        self.access_group.add(self.url_row)
        self.qr = Gtk.Picture(can_shrink=True, content_fit=Gtk.ContentFit.CONTAIN,
                              alternative_text="QR alamat kcgdesk")
        self.qr.set_size_request(232, 232)
        self.qr_frame = Gtk.Box(halign=Gtk.Align.CENTER, margin_top=12)
        self.qr_frame.add_css_class("qr-frame")
        self.qr_frame.append(self.qr)
        self.access_group.add(self.qr_frame)
        page.add(self.access_group)

        # keamanan: password
        group = Adw.PreferencesGroup(title="Keamanan")
        self.pass_row = Adw.ActionRow(title="Password", subtitle="…")
        self.pass_btn = Gtk.Button(label="Ganti…", valign=Gtk.Align.CENTER)
        self.pass_btn.connect("clicked", self.on_password)
        self.pass_row.add_suffix(self.pass_btn)
        group.add(self.pass_row)
        self.clip_row = Adw.ActionRow(title="Clipboard HP ↔ laptop", subtitle="…")
        self.clip_btn = Gtk.Button(label="Izinkan…", valign=Gtk.Align.CENTER, visible=False)
        self.clip_btn.connect("clicked", self.on_allow_clipboard)
        self.clip_row.add_suffix(self.clip_btn)
        group.add(self.clip_row)
        note = Gtk.Label(label="Menutup jendela ini tidak mematikan kcgdesk.", wrap=True, margin_top=18)
        note.add_css_class("footnote")
        group.add(note)
        page.add(group)

        view.set_content(page)
        self.toasts.set_child(view)
        self.set_content(self.toasts)

        self.active_row.connect("notify::active", self.on_active_toggled)
        self.auto_row.connect("notify::active", self.on_auto_toggled)
        self.refresh()
        GLib.timeout_add_seconds(2, self.refresh)

    # ---------- status ----------
    def refresh(self):
        state = systemctl("is-active")  # active / activating / inactive / failed
        enabled = systemctl("is-enabled") == "enabled"
        st = read_status() if state == "active" else None

        self.syncing = True
        if not self.busy:
            self.active_row.set_active(state in ("active", "activating"))
        self.auto_row.set_active(enabled)
        self.syncing = False

        if not self.busy:
            if state == "active" and not st:
                # Belum siap: menunggu Tailscale, atau dialog izin GNOME (saat pertama kali).
                self.active_row.set_subtitle(
                    "Menyalakan… Kalau muncul dialog izin GNOME, aktifkan “Allow Remote Interaction” "
                    "dan “Allow Clipboard Access”, lalu klik Share. Pastikan Tailscale sudah tersambung.")
            elif state == "active":
                n = st.get("viewers", 0) if st else 0
                sharing = st.get("sharing", False) if st else False
                if n:
                    extra = ""
                    if st.get("audio", 0):
                        extra += " · suara laptop terkirim ke HP"
                    if st.get("mic", False):
                        extra += " · mic HP dipakai"
                    self.active_row.set_subtitle(f"Menyala · {n} perangkat terhubung · layar sedang dibagikan{extra}")
                elif sharing:
                    self.active_row.set_subtitle("Menyala · berbagi layar berhenti sebentar lagi")
                else:
                    self.active_row.set_subtitle("Menyala · siap; layar dibagikan hanya saat ada yang tersambung")
            elif state == "activating":
                self.active_row.set_subtitle("Menyalakan…")
            elif state == "failed":
                self.active_row.set_subtitle("Gagal menyala. Cek log: journalctl --user -u kcgdesk")
            else:
                self.active_row.set_subtitle("Mati")

        has_pass = st.get("password", False) if st else password_configured()
        if st:
            self.url_row.set_subtitle(st.get("url", ""))
            self.copy_btn.set_sensitive(True)
            self.access_group.set_description(
                "Scan dari HP yang tersambung ke Tailscale. Alamat ini aman dibagikan karena kcgdesk meminta password."
                if has_pass else
                "QR ini memuat token akses, jadi jangan dibagikan. Atur password agar QR aman dibagikan.")
            self.show_qr()
        else:
            self.url_row.set_subtitle("Menunggu kcgdesk siap…" if state == "active"
                                      else "Nyalakan kcgdesk untuk menampilkan alamat")
            self.copy_btn.set_sensitive(False)
            self.access_group.set_description(None)
            self.qr_frame.set_visible(False)
            self.qr_key = None

        self.pass_row.set_subtitle(
            "Belum diatur · akses memakai token di QR" if not has_pass
            else "Aktif · untuk membuka kcgdesk di HP, dan membuka kunci laptop dari HP" if st and st.get("unlock")
            else "Aktif · diminta setiap membuka kcgdesk di HP")
        self.pass_btn.set_label("Ganti…" if has_pass else "Atur…")

        clip = st.get("clipboard", "") if st else ""
        if st:
            self.clip_row.set_subtitle(CLIP_TEXT.get(clip, "Menunggu kcgdesk siap…"))
        else:
            self.clip_row.set_subtitle("Statusnya tampil saat kcgdesk menyala")
        self.clip_btn.set_visible(clip == "off" and not self.busy)

        screen = st.get("screen") if st else None
        self.screen_row.set_subtitle(SCREEN_TEXT.get(screen, "") if st else "Bisa dimatikan saat kcgdesk menyala")
        self.screen_btn.set_label("Nyalakan" if screen == "off" else "Matikan")
        self.screen_btn.set_visible(screen in ("on", "off") and not self.busy)
        self.show_camera(st)
        return GLib.SOURCE_CONTINUE

    def show_camera(self, st):
        ready = camera_device() is not None
        if st and "camera" not in st:
            text = "Tersedia setelah kcgdesk dinyalakan ulang"  # yang jalan masih versi lama
        elif not ready:
            text = ("Pakai kamera HP di Zoom, Discord, atau Meet. Disiapkan sekali, dengan password laptop."
                    if self.camera_ok else "Belum didukung Ubuntu di laptop ini")
        elif st and st["camera"]:
            text = "HP sedang jadi kamera · " + ("dipakai " + st["camera_app"] if st.get("camera_app") else "belum dipakai aplikasi")
        else:
            text = f"Siap · nyalakan dari Menu di HP, lalu pilih “{CAMERA_LABEL}” di Zoom"
        self.camera_row.set_subtitle(text)
        self.camera_btn.set_label("Buka jendela" if ready else "Siapkan…")
        self.camera_btn.set_visible((ready or self.camera_ok) and not self.busy)

    def show_qr(self):
        path = os.path.join(RUNTIME, "qr.svg")
        try:
            key = os.stat(path).st_mtime_ns
        except OSError:
            self.qr_frame.set_visible(False)
            return
        if key != self.qr_key:
            self.qr.set_file(Gio.File.new_for_path(path))
            self.qr_key = key
        self.qr_frame.set_visible(True)

    # ---------- aksi ----------
    def run(self, argv, done, ok_msg, stdin_text=None):
        """Jalankan perintah tanpa membekukan jendela; done(ok, pesan)."""
        flags = Gio.SubprocessFlags.STDOUT_PIPE | Gio.SubprocessFlags.STDERR_PIPE
        if stdin_text is not None:
            flags |= Gio.SubprocessFlags.STDIN_PIPE
        try:
            proc = Gio.Subprocess.new(argv, flags)
        except GLib.Error as e:
            done(False, "Gagal: " + e.message)
            return

        def finished(p, res):
            try:
                _, _out, err = p.communicate_utf8_finish(res)
                ok = p.get_successful()
            except GLib.Error as e:
                ok, err = False, e.message
            lines = (err or "").strip().splitlines()
            done(ok, ok_msg if ok else "Gagal: " + (lines[-1] if lines else "perintah tidak berhasil"))

        proc.communicate_utf8_async(stdin_text, None, finished)

    def finish(self, ok, msg):
        self.busy = False
        self.toast(msg)
        self.refresh()

    def toast(self, text):
        self.toasts.add_toast(Adw.Toast(title=text, timeout=3))

    def on_active_toggled(self, row, _pspec):
        if self.syncing:
            return
        on = row.get_active()
        self.busy = True
        row.set_subtitle("Menyalakan…" if on else "Mematikan…")
        self.run(["systemctl", "--user", "start" if on else "stop", SERVICE], self.finish,
                 "kcgdesk dinyalakan" if on else "kcgdesk dimatikan")

    def on_auto_toggled(self, row, _pspec):
        if self.syncing:
            return
        on = row.get_active()
        self.run(["systemctl", "--user", "enable" if on else "disable", SERVICE], self.finish,
                 "kcgdesk akan menyala otomatis saat login" if on else "kcgdesk tidak lagi menyala otomatis")

    def on_copy(self, _btn):
        st = read_status()
        if st and st.get("url"):
            self.get_clipboard().set(st["url"])
            self.toast("Alamat disalin")

    def on_screen(self, _btn):
        # Hanya ke proses utama: encoder di dalam service yang sama akan mati oleh sinyal ini.
        dark = (read_status() or {}).get("screen") == "off"
        self.run(["systemctl", "--user", "kill", "--kill-whom=main", "--signal=" + ("SIGUSR2" if dark else "SIGUSR1"), SERVICE],
                 self.finish, "Layar laptop dinyalakan" if dark else "Layar laptop dimatikan")

    def on_camera(self, _btn):
        if camera_device() is None:
            self.busy = True
            self.camera_btn.set_visible(False)
            self.run(["pkexec", "/bin/sh", camera_setup_script()], self.camera_prepared,
                     f"Siap. Nyalakan dari Menu di HP, lalu pilih “{CAMERA_LABEL}” di Zoom")
            return
        if not self.camera_win:
            try:
                gi.require_version("Gst", "1.0")
            except ValueError:
                self.toast("Pasang dulu paket gir1.2-gstreamer-1.0 dan gstreamer1.0-gtk4")
                return
            self.camera_win = CameraWindow(self)
            # bukan "destroy": itu baru datang setelah rujukan di sini dilepas
            self.camera_win.connect("close-request", lambda _w: setattr(self, "camera_win", None))
        self.camera_win.present()

    def camera_prepared(self, ok, msg):
        # pkexec: pengguna menutup dialog password
        self.finish(ok, msg if ok or "dismissed" not in msg else "Dibatalkan")

    def on_password(self, _btn):
        dialog = Adw.AlertDialog(
            heading="Password kcgdesk",
            body="Diminta setiap kali membuka kcgdesk di HP. Minimal 8 karakter. "
                 "Password lama, termasuk yang tersimpan di HP, langsung tidak berlaku.")
        box = Gtk.ListBox(selection_mode=Gtk.SelectionMode.NONE)
        box.add_css_class("boxed-list")
        p1 = Adw.PasswordEntryRow(title="Password baru")
        p2 = Adw.PasswordEntryRow(title="Ulangi password")
        box.append(p1)
        box.append(p2)
        dialog.set_extra_child(box)
        dialog.add_response("cancel", "Batal")
        dialog.add_response("save", "Simpan")
        dialog.set_response_appearance("save", Adw.ResponseAppearance.SUGGESTED)
        dialog.set_response_enabled("save", False)
        dialog.set_default_response("save")
        dialog.set_close_response("cancel")

        def validate(*_):
            a, b = p1.get_text(), p2.get_text()
            dialog.set_response_enabled("save", len(a) >= 8 and a == b)
            if b and a != b:
                p2.add_css_class("error")
            else:
                p2.remove_css_class("error")

        p1.connect("changed", validate)
        p2.connect("changed", validate)
        dialog.connect("response", lambda _d, resp: resp == "save" and self.save_password(p1.get_text()))
        dialog.present(self)

    def on_allow_clipboard(self, _btn):
        dialog = Adw.AlertDialog(
            heading="Izinkan clipboard",
            body="kcgdesk dinyalakan ulang, lalu GNOME menampilkan dialog izin berbagi layar. "
                 "Pastikan “Allow Remote Interaction” dan “Allow Clipboard Access” menyala, lalu klik Share. "
                 "HP yang sedang tersambung terputus sebentar.")
        dialog.add_response("cancel", "Batal")
        dialog.add_response("allow", "Lanjut")
        dialog.set_response_appearance("allow", Adw.ResponseAppearance.SUGGESTED)
        dialog.set_default_response("allow")
        dialog.set_close_response("cancel")
        dialog.connect("response", lambda _d, resp: resp == "allow" and self.reset_permission())
        dialog.present(self)

    def reset_permission(self):
        # Izin lama dibuat tanpa clipboard; GNOME memakai isinya apa adanya. Lupakan,
        # supaya kcgdesk meminta izin baru (dengan clipboard) saat menyala.
        try:
            os.remove(TOKEN_FILE)
        except FileNotFoundError:
            pass
        except OSError as e:
            self.toast("Gagal: " + e.strerror)
            return
        self.busy = True
        self.clip_btn.set_visible(False)
        self.active_row.set_subtitle("Menyalakan ulang… Setujui dialog izin GNOME yang muncul.")
        self.run(["systemctl", "--user", "restart", SERVICE], self.finish,
                 "kcgdesk dinyalakan ulang; setujui dialog izin GNOME")

    def save_password(self, password):
        def saved(ok, msg):
            if not ok:
                self.toast(msg)
            elif systemctl("is-active") == "active":
                # terapkan sekarang; HP yang sedang terhubung diminta password baru
                self.run(["systemctl", "--user", "restart", SERVICE], self.finish,
                         "Password disimpan; kcgdesk dinyalakan ulang")
            else:
                self.finish(True, "Password disimpan")

        # lewat stdin, bukan argumen: password tidak muncul di daftar proses
        self.run([DESK, "-set-password"], saved, "Password disimpan", stdin_text=password + "\n")


class App(Adw.Application):
    def __init__(self):
        super().__init__(application_id=APP_ID, flags=Gio.ApplicationFlags.DEFAULT_FLAGS)

    def do_startup(self):
        Adw.Application.do_startup(self)
        css = Gtk.CssProvider()
        css.load_from_string(CSS)
        Gtk.StyleContext.add_provider_for_display(Gdk.Display.get_default(), css,
                                                  Gtk.STYLE_PROVIDER_PRIORITY_APPLICATION)

    def do_activate(self):
        (self.props.active_window or Window(self)).present()


if __name__ == "__main__":
    raise SystemExit(App().run(None))
