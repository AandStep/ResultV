import { useTranslation } from "react-i18next";
import { Button, Dialog } from "../../components/kit";

export default function TelegramSubscriptionImportDialog({
  choices, selectedIds, importing, error, onToggle, onImport, onClose,
}) {
  const { t, i18n } = useTranslation();
  const title = t("buy.import.title");
  const firstAvailable = choices.find((item) => item.active && !item.added);
  const dateFormatter = new Intl.DateTimeFormat(i18n.resolvedLanguage || "en", { dateStyle: "medium" });

  return (
    <Dialog
      className={`rv-telegram-import${importing ? " rv-dialog--busy" : ""}`}
      icon="tg"
      title={title}
      subtitle={t("buy.import.subtitle")}
      showClose={false}
      aria-label={title}
      aria-busy={importing}
      onClose={importing ? undefined : onClose}
      actions={
        <>
          <Button disabled={importing} onClick={onClose} autoFocus={!firstAvailable}>
            {t("common.cancel")}
          </Button>
          <Button variant="green" disabled={importing || selectedIds.length === 0} onClick={onImport}>
            {t(importing ? "buy.import.importing" : "buy.import.add")}
          </Button>
        </>
      }
    >
      <div className="rv-telegram-import__list">
        {choices.map((item) => (
          <label key={item.id} className="rv-telegram-import__choice">
            <input
              type="checkbox"
              checked={item.added || selectedIds.includes(item.id)}
              disabled={importing || !item.active || item.added}
              autoFocus={item.id === firstAvailable?.id}
              onChange={() => onToggle(item.id)}
            />
            <span>
              <span className="rv-telegram-import__name">{item.name || "ResultV"}</span>
              {item.added && <small>{t("buy.import.added")}</small>}
              {!item.active && <small>{t("buy.import.inactive")}</small>}
              {item.active && !item.added && item.expireUnix > 0 && (
                <small>{t("buy.import.validUntil", { date: dateFormatter.format(item.expireUnix * 1000) })}</small>
              )}
            </span>
          </label>
        ))}
      </div>
      {error && <p className="rv-dialog__text" role="alert">{t("buy.import.failed")}</p>}
    </Dialog>
  );
}
