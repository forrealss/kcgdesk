// Slider mic selalu tampil di menu kanan atas GNOME, di bawah slider volume.
//
// GNOME menampilkannya hanya selama ada aplikasi yang merekam, jadi slidernya
// hilang-muncul, dan mic (termasuk "Mic HP (kcgdesk)") tidak bisa dipilih di sana
// sebelum dipakai. Di sini slidernya selalu ada. Ikon mic di bar atas dibiarkan
// seperti aslinya: hanya muncul selama mic benar-benar dipakai.
//
// Dipasang dan dinyalakan dengan linux/slider-mic.sh.

import GLib from 'gi://GLib';

import {Extension, InjectionManager} from 'resource:///org/gnome/shell/extensions/extension.js';
import * as Main from 'resource:///org/gnome/shell/ui/main.js';

const TUNGGU_MS = 200, BATAS = 150; // paling lama 30 detik

export default class SliderMic extends Extension {
    enable() {
        this._injections = new InjectionManager();
        if (this._attach())
            return;
        // Saat login, isi menunya bisa belum selesai disiapkan GNOME.
        let tries = 0;
        this._timer = GLib.timeout_add(GLib.PRIORITY_DEFAULT, TUNGGU_MS, () => {
            if (!this._attach() && ++tries < BATAS)
                return GLib.SOURCE_CONTINUE;
            this._timer = 0;
            return GLib.SOURCE_REMOVE;
        });
    }

    // _attach: false kalau slidernya belum ada (atau susunan GNOME-nya berubah;
    // dalam hal itu tidak ada yang diubah).
    _attach() {
        const input = Main.panel.statusArea.quickSettings?._volumeInput;
        const slider = input?._input, icon = input?._indicator;
        if (!slider?._sync || !slider._shouldBeVisible || !icon)
            return false;

        this._injections.overrideMethod(slider, '_shouldBeVisible', () => function () {
            return Boolean(this._stream); // tidak ada mic sama sekali: tidak ada yang diatur
        });
        // Ikon di bar atas mengikuti tampil tidaknya slider; dikembalikan ke
        // "ada yang merekam" setiap slidernya diperbarui.
        this._injections.overrideMethod(slider, '_sync', original => function () {
            original.call(this);
            icon.visible = Boolean(this._stream && this._showInput);
        });
        this._slider = slider;
        slider._sync();
        return true;
    }

    disable() {
        if (this._timer)
            GLib.source_remove(this._timer);
        this._timer = 0;
        this._injections.clear();
        this._injections = null;
        this._slider?._sync();
        this._slider = null;
    }
}
