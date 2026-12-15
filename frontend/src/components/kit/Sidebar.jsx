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


import { useId } from "react";
import MenuBtn from "./MenuBtn";
import "./Sidebar.css";

function ResultVLogo({ className }) {
  const uid = useId();
  const g0 = `${uid}-p0`;
  const g1 = `${uid}-p1`;
  const g2 = `${uid}-p2`;
  return (
    <svg
      className={className}
      preserveAspectRatio="none"
      overflow="visible"
      width="24"
      height="30"
      viewBox="0 0 24 30"
      fill="none"
      role="img"
      aria-label="ResultV"
      xmlns="http://www.w3.org/2000/svg"
    >
      <g>
        <path
          d="M12 30C8.525 29.125 5.656 27.131 3.393 24.018C1.13 20.905 -0.000999337 17.449 6.62544e-07 13.65V4.5L12 0L24 4.5V13.65C24 17.45 22.869 20.9065 20.607 24.0195C18.345 27.1325 15.476 29.126 12 30Z"
          fill={`url(#${g0})`}
        />
        <path
          d="M10.4646 9.85327C11.888 8.36386 14.137 7.46832 17.2115 7.16667V11.0693H13.8808C12.8559 11.0693 12.0968 11.3238 11.6033 11.8329C11.1289 12.3231 10.8252 12.9264 10.6924 13.6428C10.5785 14.3592 10.5216 15.2736 10.5216 16.386V22.8056H5.96667V7.39291H9.92372L10.4646 9.85327Z"
          fill={`url(#${g1})`}
        />
        <path
          d="M18.2217 22.0077C17.577 22.5396 16.7908 22.8056 15.8632 22.8056C15.275 22.8056 14.7094 22.6957 14.1665 22.476C13.6348 22.2448 13.1936 21.8863 12.843 21.4007C12.5036 20.9151 12.3339 20.3081 12.3339 19.5796C12.3339 18.8512 12.5036 18.2442 12.843 17.7585C13.1936 17.2729 13.6348 16.9145 14.1665 16.6832C14.7094 16.452 15.275 16.3364 15.8632 16.3364C16.7908 16.3364 17.577 16.6081 18.2217 17.1515C18.8665 17.6834 19.1889 18.4928 19.1889 19.5796C19.1889 20.6665 18.8665 21.4759 18.2217 22.0077Z"
          fill={`url(#${g2})`}
        />
      </g>
      <defs>
        <linearGradient id={g0} x1="12" y1="0" x2="12" y2="30" gradientUnits="userSpaceOnUse">
          <stop stopColor="#007E3A" />
          <stop offset="1" stopColor="#00A819" />
        </linearGradient>
        <linearGradient id={g1} x1="12.5778" y1="7.16667" x2="12.5778" y2="22.8056" gradientUnits="userSpaceOnUse">
          <stop stopColor="white" />
          <stop offset="1" stopColor="white" stopOpacity="0" />
        </linearGradient>
        <linearGradient id={g2} x1="12.5778" y1="7.16667" x2="12.5778" y2="22.8056" gradientUnits="userSpaceOnUse">
          <stop stopColor="white" />
          <stop offset="1" stopColor="white" stopOpacity="0" />
        </linearGradient>
      </defs>
    </svg>
  );
}

/**
 * Боковое меню (Figma node 6492:1648).
 *
 * Пункты приходят списком `{ key, icon, label }`; подписи видны только в
 * развёрнутом виде. Нижний пункт (в макете «Настройки») передаётся отдельно —
 * он прижат к низу.
 *
 * `version` — вторая строка под названием (Figma 6492:1403). Приходит пропом,
 * как заголовок у шапки: кит не знает, откуда берётся версия.
 *
 * `state` нужен витрине кита, чтобы показать вариант OpenHover без курсора.
 */
export default function Sidebar({
  opened = false,
  version = "",
  items = [],
  bottomItem,
  activeKey,
  onSelect,
  onToggle,
  state,
  className = "",
  ...rest
}) {
  const renderItem = (item) => (
    <MenuBtn
      key={item.key}
      icon={item.icon}
      data-icon={item.icon}
      label={item.label}
      showLabel={opened}
      active={item.key === activeKey}
      onClick={onSelect ? () => onSelect(item.key) : undefined}
    />
  );

  return (
    <nav
      className={`rv-sidebar rv-border rv-border--static ${className}`}
      data-opened={opened}
      data-state={state}
      {...rest}
    >
      <div className="rv-sidebar__top">
        <div className="rv-sidebar__logo-row">
          <button type="button" className="rv-sidebar__logo-btn" onClick={onToggle}>
            <span className="rv-sidebar__logo-stack">
              <ResultVLogo className="rv-sidebar__logo" />
              <span className="rv-sidebar__toggle-icon rv-sidebar__logo-toggle" aria-hidden="true" />
            </span>
            {/* Название и кнопка свёртки всегда в разметке, видимость держит
                CSS — тем же ходом, что и подписи пунктов, чтобы всё
                появлялось разом и внутри уже раздвинутого сайдбара. */}
            <span className="rv-sidebar__wordmark" data-visible={opened}>
              <span className="rv-sidebar__name">ResultV</span>
              {version && <span className="rv-sidebar__version">{version}</span>}
            </span>
          </button>
          <button
            type="button"
            className="rv-sidebar__collapse"
            data-visible={opened}
            tabIndex={opened ? undefined : -1}
            aria-hidden={opened ? undefined : true}
            onClick={onToggle}
          >
            <span className="rv-sidebar__toggle-icon" aria-hidden="true" />
          </button>
        </div>
        <div className="rv-sidebar__items">{items.map(renderItem)}</div>
      </div>
      {bottomItem && renderItem(bottomItem)}
    </nav>
  );
}
