/*
 * Copyright (C) 2026 ResultV
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU General Public License for more details.
 *
 * You should have received a copy of the GNU General Public License
 * along with this program.  If not, see <https://www.gnu.org/licenses/>.
 */

import React, { useEffect, useState } from "react";
import { Globe, Server } from "lucide-react";

// Bundle all 4x3 country flags locally from flag-icons so flags render
// immediately on startup and work completely offline (no cdnjs.cloudflare.com).
const FLAG_MODULES = import.meta.glob(
  "../../../node_modules/flag-icons/flags/4x3/*.svg",
  { eager: true, as: "url" },
);

const FLAG_URLS = Object.create(null);
for (const [path, url] of Object.entries(FLAG_MODULES)) {
  const match = /\/([a-z0-9-]+)\.svg$/i.exec(path);
  if (match) {
    FLAG_URLS[match[1].toLowerCase()] = url;
  }
}

export const FlagIcon = ({ code, className = "" }) => {
  const [imgError, setImgError] = useState(false);

  useEffect(() => {
    setImgError(false);
  }, [code]);

  if (!code || code === "unknown" || code === "🌐")
    return <Globe className="w-6 h-6 text-[color:var(--rv-white-a50)] shrink-0" />;
  if (code === "local" || code === "🏠")
    return <Server className="w-6 h-6 text-[color:var(--rv-white-a50)] shrink-0" />;

  let isoCode = null;

  if (/^[a-zA-Z]{2}$/.test(code)) {
    isoCode = code.toLowerCase();
  } else {
    const clean = code.replace(/[\uFE0F]/g, "").trim();
    if (clean.length > 0) {
      const cp1 = clean.codePointAt(0);
      if (cp1 >= 0x1f1e6 && cp1 <= 0x1f1ff) {
        const cp2 = clean.codePointAt(2);
        if (cp2 >= 0x1f1e6 && cp2 <= 0x1f1ff) {
          isoCode =
            String.fromCharCode(cp1 - 0x1f1e6 + 97) +
            String.fromCharCode(cp2 - 0x1f1e6 + 97);
        }
      }
    }
  }

  const flagSrc = isoCode ? FLAG_URLS[isoCode] : undefined;

  if (isoCode && flagSrc && !imgError) {
    return (
      <img
        src={flagSrc}
        alt={isoCode.toUpperCase()}
        className={`block shrink-0 object-contain ${className}`}
        style={{ width: "24px", height: "18px", borderRadius: "2px" }}
        onError={() => setImgError(true)}
      />
    );
  }

  return (
    <span className="text-sm font-bold uppercase tracking-wider text-[color:var(--rv-white-a80)] shrink-0 font-sans">
      {isoCode || code}
    </span>
  );
};
