import { useTranslation } from "react-i18next";
import { Button, Dialog, Tumbler } from "../../components/kit";
import { countServerTypes, SubscriptionServerBadges } from "./AddConfirmDialog";

export default function TelegramSubscriptionImportDialog({
  choices, selectedIds, importing, error, onToggle, onImport, onClose,
}) {
  const { t } = useTranslation();
  const title = t("buy.import.title");
  const firstAvailable = choices.find((item) => item.active && !item.added);

  return (
    <Dialog
      className={importing ? "rv-dialog--busy" : undefined}
      icon="shield"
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
      <div className="rv-add-confirm rv-scroll-dialog">
        {choices.map((item) => {
          const name = item.name || "ResultV";
          const status = item.added ? "buy.import.added" : !item.active ? "buy.import.inactive" : null;

          return (
            <section key={item.id} className="rv-add-confirm__field" aria-label={name}>
              <div className="flex items-center justify-between gap-2">
                <div className="min-w-0">
                  <p className="rv-dialog__text break-words">{name}</p>
                  {status && <p className="rv-dialog__subtitle">{t(status)}</p>}
                </div>
                <Tumbler
                  aria-label={name}
                  className="shrink-0"
                  checked={item.added || selectedIds.includes(item.id)}
                  disabled={importing || !item.active || item.added}
                  autoFocus={item.id === firstAvailable?.id}
                  onChange={() => onToggle(item.id)}
                />
              </div>
              {(item.active || item.added) && (
                item.serverTypes?.length ? (
                  <SubscriptionServerBadges items={countServerTypes(item.serverTypes)} />
                ) : (
                  <p className="rv-dialog__subtitle" role="status">
                    {t(item.serverTypes ? "buy.import.previewUnavailable" : "buy.import.previewLoading")}
                  </p>
                )
              )}
            </section>
          );
        })}
      </div>
      {error && <p className="rv-dialog__text" role="alert">{t("buy.import.failed")}</p>}
    </Dialog>
  );
}
