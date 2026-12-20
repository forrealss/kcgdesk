#!/usr/bin/python3
"""kcgdesk: panel kontrol di laptop.

Hidupkan/matikan kcgdesk, atur agar menyala otomatis saat login, lihat alamat
dan QR untuk HP, serta ganti password. kcgdesk sendiri berjalan sebagai service
systemd user (kcgdesk.service); aplikasi ini hanya mengendalikannya, jadi
menutup jendela tidak mematikan kcgdesk.
"""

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

CSS = """
.qr-frame { background: white; border-radius: 12px; padding: 12px; }
.footnote { opacity: 0.7; }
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


def password_configured():
    try:
        with open(ENV_FILE, encoding="utf-8") as f:
            return any(line.startswith("DESK_PASSWORD_HASH=") for line in f)
    except OSError:
        return False


class Window(Adw.ApplicationWindow):
    def __init__(self, app):
        super().__init__(application=app, title="kcgdesk", default_width=440, default_height=740)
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
        group.add(self.active_row)
        group.add(self.auto_row)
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
            "Aktif · diminta setiap membuka kcgdesk di HP" if has_pass else "Belum diatur · akses memakai token di QR")
        self.pass_btn.set_label("Ganti…" if has_pass else "Atur…")

        clip = st.get("clipboard", "") if st else ""
        if st:
            self.clip_row.set_subtitle(CLIP_TEXT.get(clip, "Menunggu kcgdesk siap…"))
        else:
            self.clip_row.set_subtitle("Statusnya tampil saat kcgdesk menyala")
        self.clip_btn.set_visible(clip == "off" and not self.busy)
        return GLib.SOURCE_CONTINUE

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
