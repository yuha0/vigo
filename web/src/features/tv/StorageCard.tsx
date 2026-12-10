import { HardDrive } from "lucide-react";
import { Link } from "react-router";

import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { useTVStorage } from "@/features/gallery/library-queries";
import { LimitForm, StorageMeter } from "@/features/gallery/TvStorage";

/** How much of the TV vigo uses, and the limit a sync keeps to. */
export function StorageCard() {
  const storage = useTVStorage();
  const st = storage.data?.storage;
  return (
    <Card>
      <CardContent className="grid gap-5">
        {st ? (
          <>
            <StorageMeter storage={st} />
            <LimitForm key={String(st.limitBytes)} storage={st} />
            <div>
              <Button variant="outline" asChild>
                <Link to="/gallery?storage=1">
                  <HardDrive /> Manage what's on the TV
                </Link>
              </Button>
            </div>
          </>
        ) : storage.isError ? (
          <p className="text-muted-foreground">Couldn't load the TV storage.</p>
        ) : (
          <Skeleton className="h-24 w-full" />
        )}
      </CardContent>
    </Card>
  );
}
